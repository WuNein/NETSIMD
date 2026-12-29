//go:build ignore

#define _GNU_SOURCE
#include <dlfcn.h>
#include <poll.h>
#include <stdint.h>
#include <string.h>
#include <unistd.h>

/* Pin glibc symbols to GLIBC_2.2.5 so the .so loads cleanly on glibc 2.34+ */
#if defined(__x86_64__)
__asm__(".symver dlsym,dlsym@GLIBC_2.2.5");
__asm__(".symver dlopen,dlopen@GLIBC_2.2.5");
__asm__(".symver poll,poll@GLIBC_2.2.5");
#endif

typedef void pcap_t;
struct pcap_pkthdr;

typedef pcap_t *(*fn_pcap_open_live)(const char *, int, int, int, char *);
typedef pcap_t *(*fn_pcap_create)(const char *, char *);
typedef int (*fn_pcap_set_int)(pcap_t *, int);
typedef int (*fn_pcap_activate)(pcap_t *);
typedef int (*fn_pcap_setnonblock)(pcap_t *, int, char *);
typedef int (*fn_pcap_get_selectable_fd)(pcap_t *);
typedef int (*fn_pcap_next_ex)(pcap_t *, struct pcap_pkthdr **, const unsigned char **);
typedef void (*fn_pcap_close)(pcap_t *);

static void                     *g_pcap_lib;
static fn_pcap_open_live         real_open_live;
static fn_pcap_create            real_create;
static fn_pcap_set_int           real_set_snaplen;
static fn_pcap_set_int           real_set_promisc;
static fn_pcap_set_int           real_set_immediate;
static fn_pcap_set_int           real_set_timeout;
static fn_pcap_activate          real_activate;
static fn_pcap_setnonblock       real_setnonblock;
static fn_pcap_get_selectable_fd real_get_fd;
static fn_pcap_next_ex           real_next_ex;
static fn_pcap_close             real_close;

#ifndef FASTIO_WAIT_MS
#define FASTIO_WAIT_MS 50
#endif

#ifndef FASTIO_READ_TRIES
#define FASTIO_READ_TRIES 1
#endif

#define MAX_HANDLES 256
static struct {
    pcap_t *p;
    int fd;
} g_handles[MAX_HANDLES];
static volatile int g_lock = 0;

static inline void lock_acquire(void) {
    while (__sync_lock_test_and_set(&g_lock, 1)) {}
}
static inline void lock_release(void) {
    __sync_lock_release(&g_lock);
}

static void init_syms(void) {
    if (__builtin_expect(real_next_ex != NULL && real_open_live != NULL, 1))
        return;
    lock_acquire();
    if (!g_pcap_lib) {
        g_pcap_lib = dlopen("/usr/lib64/libpcap.so.1.10.4", RTLD_LAZY | RTLD_LOCAL);
        if (!g_pcap_lib) g_pcap_lib = dlopen("libpcap.so.1", RTLD_LAZY | RTLD_LOCAL);
    }
    void *src = g_pcap_lib ? g_pcap_lib : RTLD_NEXT;
    if (!real_open_live)    real_open_live    = (fn_pcap_open_live)dlsym(src, "pcap_open_live");
    if (!real_create)       real_create       = (fn_pcap_create)dlsym(src, "pcap_create");
    if (!real_set_snaplen)  real_set_snaplen  = (fn_pcap_set_int)dlsym(src, "pcap_set_snaplen");
    if (!real_set_promisc)  real_set_promisc  = (fn_pcap_set_int)dlsym(src, "pcap_set_promisc");
    if (!real_set_immediate)real_set_immediate= (fn_pcap_set_int)dlsym(src, "pcap_set_immediate_mode");
    if (!real_set_timeout)  real_set_timeout  = (fn_pcap_set_int)dlsym(src, "pcap_set_timeout");
    if (!real_activate)     real_activate     = (fn_pcap_activate)dlsym(src, "pcap_activate");
    if (!real_setnonblock)  real_setnonblock  = (fn_pcap_setnonblock)dlsym(src, "pcap_setnonblock");
    if (!real_get_fd)       real_get_fd       = (fn_pcap_get_selectable_fd)dlsym(src, "pcap_get_selectable_fd");
    if (!real_next_ex)      real_next_ex      = (fn_pcap_next_ex)dlsym(src, "pcap_next_ex");
    if (!real_close)        real_close        = (fn_pcap_close)dlsym(src, "pcap_close");
    lock_release();
}

static void register_handle(pcap_t *p, int fd) {
    lock_acquire();
    for (int i = 0; i < MAX_HANDLES; i++) {
        if (g_handles[i].p == NULL || g_handles[i].p == p) {
            g_handles[i].p = p;
            g_handles[i].fd = fd;
            break;
        }
    }
    lock_release();
}

static int lookup_fd(pcap_t *p) {
    for (int i = 0; i < MAX_HANDLES; i++) {
        if (g_handles[i].p == p)
            return g_handles[i].fd;
    }
    return -1;
}

static void unregister_handle(pcap_t *p) {
    lock_acquire();
    for (int i = 0; i < MAX_HANDLES; i++) {
        if (g_handles[i].p == p) {
            g_handles[i].p = NULL;
            g_handles[i].fd = -1;
            break;
        }
    }
    lock_release();
}

pcap_t *pcap_open_live(const char *device, int snaplen, int promisc, int to_ms, char *errbuf) {
    init_syms();
    /* libsfe.so DrvOpenRaw calls pcap_open_live(dev, 65535, promisc, -1, errbuf)
       and then calls usleep(5000) whenever pcap_next_ex returns 0.
       Convert to immediate-mode + event-driven poll() with 0% idle CPU. */
    if (to_ms < 0 && real_create && real_set_snaplen && real_set_promisc &&
        real_set_immediate && real_set_timeout && real_activate &&
        real_setnonblock && real_get_fd) {
        pcap_t *p = real_create(device, errbuf);
        if (p) {
            real_set_snaplen(p, snaplen);
            real_set_promisc(p, promisc);
            real_set_immediate(p, 1);
            real_set_timeout(p, 1);
            if (real_activate(p) >= 0) {
                char nb_err[256];
                real_setnonblock(p, 1, nb_err);
                int fd = real_get_fd(p);
                if (fd >= 0) {
                    register_handle(p, fd);
                    return p;
                }
            }
            if (real_close) real_close(p);
        }
    }
    return real_open_live ? real_open_live(device, snaplen, promisc, to_ms, errbuf) : NULL;
}

int pcap_next_ex(pcap_t *p, struct pcap_pkthdr **pkt_header, const unsigned char **pkt_data) {
    init_syms();
    if (!real_next_ex) return -1;
    int rc = real_next_ex(p, pkt_header, pkt_data);
    if (rc != 0)
        return rc;

    int fd = lookup_fd(p);
    if (fd >= 0) {
        struct pollfd pfd;
        pfd.fd = fd;
        pfd.events = POLLIN;
        pfd.revents = 0;
        /* A longer idle timeout reduces returns to the caller's fixed sleep. */
        /* A readable socket can contain only outgoing frames discarded
           by libpcap. Re-arm before returning to the driver's idle sleep.
           Bound the retries so a continuously filtered stream yields. */
        for (int attempt = 0; attempt < FASTIO_READ_TRIES; ++attempt) {
            int prc = poll(&pfd, 1, FASTIO_WAIT_MS);
            if (prc <= 0 || !(pfd.revents & POLLIN)) break;
            rc = real_next_ex(p, pkt_header, pkt_data);
            if (rc != 0) return rc;
        }
    }
    return 0;
}

void pcap_close(pcap_t *p) {
    init_syms();
    unregister_handle(p);
    if (real_close) real_close(p);
}
