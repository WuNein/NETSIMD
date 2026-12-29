/*
 * Minimal zero-dependency i386 static AR2220 port bridge for Linux 3.0.21+.
 * Bridges AF_PACKET (SOCK_RAW, promiscuous) <-> VRP UDP (127.0.0.1:20000+i <-> 10000+i).
 *
 * Key fix over stock ar-port-bridge:
 *   1. Enables PACKET_AUXDATA + recvmsg() to re-insert 802.1Q VLAN tags that
 *      Linux 3.0.21 __netif_receive_skb() strips into skb->vlan_tci.
 *   2. Pads runt RX frames (<60B untagged, <64B 802.1Q tagged) from virtual
 *      peers (e.g. Docker veth) to standard Ethernet minimum frame lengths.
 *   3. Responds to VRP's 4-byte carrier query (00 00 00 01 -> 00 00 00 02)
 *      based on /sys/class/net/<nic>/carrier.
 */
typedef unsigned char  uint8_t;
typedef short          int16_t;
typedef unsigned short uint16_t;
typedef int            int32_t;
typedef unsigned int   uint32_t;
typedef unsigned int   uintptr_t;

#define MAX_PORTS 27
#define AF_INET   2
#define AF_PACKET 17
#define SOCK_DGRAM 2
#define SOCK_RAW   3
#define ETH_P_ALL_BE 0x0300 /* htons(0x0003) */

#define SOL_PACKET 263
#define PACKET_ADD_MEMBERSHIP 1
#define PACKET_AUXDATA 8
#define PACKET_MR_PROMISC 1
#define PACKET_OUTGOING 4
#define TP_STATUS_VLAN_VALID (1u << 4)

#define SIOCGIFINDEX 0x8933
#define POLLIN 0x0001
#define O_RDONLY 0

/* i386 syscall numbers */
#define NR_exit       1
#define NR_read       3
#define NR_write      4
#define NR_open       5
#define NR_close      6
#define NR_time       13
#define NR_ioctl      54
#define NR_socketcall 102
#define NR_poll       168

/* socketcall subcodes */
#define SYS_SOCKET     1
#define SYS_BIND       2
#define SYS_SEND       9
#define SYS_SENDTO     11
#define SYS_RECVFROM   12
#define SYS_SETSOCKOPT 14
#define SYS_RECVMSG    17

static inline int32_t sc1(int nr, uint32_t a1) {
    int32_t r;
    __asm__ volatile("int $0x80" : "=a"(r) : "a"(nr), "b"(a1) : "memory");
    return r;
}
static inline int32_t sc2(int nr, uint32_t a1, uint32_t a2) {
    int32_t r;
    __asm__ volatile("int $0x80" : "=a"(r) : "a"(nr), "b"(a1), "c"(a2) : "memory");
    return r;
}
static inline int32_t sc3(int nr, uint32_t a1, uint32_t a2, uint32_t a3) {
    int32_t r;
    __asm__ volatile("int $0x80" : "=a"(r) : "a"(nr), "b"(a1), "c"(a2), "d"(a3) : "memory");
    return r;
}
static int32_t sockcall(int call, uint32_t *args) {
    return sc2(NR_socketcall, (uint32_t)call, (uint32_t)(uintptr_t)args);
}

static uint16_t htons16(uint16_t v) { return (uint16_t)((v >> 8) | (v << 8)); }
static uint32_t htonl32(uint32_t v) {
    return ((v & 0x000000FFu) << 24) | ((v & 0x0000FF00u) << 8) |
           ((v & 0x00FF0000u) >> 8)  | ((v & 0xFF000000u) >> 24);
}

static void memzero(void *p, uint32_t n) {
    uint8_t *b = (uint8_t *)p;
    for (uint32_t i = 0; i < n; i++) b[i] = 0;
}
static void memcopy(void *dst, const void *src, uint32_t n) {
    uint8_t *d = (uint8_t *)dst;
    const uint8_t *s = (const uint8_t *)src;
    for (uint32_t i = 0; i < n; i++) d[i] = s[i];
}
static uint32_t slen(const char *s) {
    uint32_t n = 0;
    while (s[n]) n++;
    return n;
}

struct sockaddr_in {
    uint16_t sin_family;
    uint16_t sin_port;
    uint32_t sin_addr;
    uint8_t  sin_zero[8];
};

struct sockaddr_ll {
    uint16_t sll_family;
    uint16_t sll_protocol;
    int32_t  sll_ifindex;
    uint16_t sll_hatype;
    uint8_t  sll_pkttype;
    uint8_t  sll_halen;
    uint8_t  sll_addr[8];
};

struct packet_mreq {
    int32_t  mr_ifindex;
    uint16_t mr_type;
    uint16_t mr_alen;
    uint8_t  mr_address[8];
};

struct iovec {
    void    *iov_base;
    uint32_t iov_len;
};

struct msghdr {
    void         *msg_name;
    uint32_t      msg_namelen;
    struct iovec *msg_iov;
    uint32_t      msg_iovlen;
    void         *msg_control;
    uint32_t      msg_controllen;
    int32_t       msg_flags;
};

struct cmsghdr {
    uint32_t cmsg_len;
    int32_t  cmsg_level;
    int32_t  cmsg_type;
};

struct tpacket_auxdata {
    uint32_t tp_status;
    uint32_t tp_len;
    uint32_t tp_snaplen;
    uint16_t tp_mac;
    uint16_t tp_net;
    uint16_t tp_vlan_tci;
    uint16_t tp_padding;
};

struct pollfd {
    int32_t fd;
    int16_t events;
    int16_t revents;
};

struct port_state {
    const char *nic;
    int32_t     ifindex;
    int32_t     pkt_fd;
    int32_t     udp_fd;
    int32_t     carrier;
    struct sockaddr_in vrp_addr;
};

static struct port_state g_ports[MAX_PORTS];
static struct pollfd     g_pfds[MAX_PORTS * 2];
static uint8_t           g_rxbuf[2048];
static uint8_t           g_txbuf[2048];
static uint8_t           g_cmsg[256];

static int32_t read_carrier(const char *nic) {
    char path[96];
    const char *p1 = "/sys/class/net/";
    const char *p2 = "/carrier";
    uint32_t o = 0;
    for (uint32_t i = 0; p1[i]; i++) path[o++] = p1[i];
    for (uint32_t i = 0; nic[i] && o < 70; i++) path[o++] = nic[i];
    for (uint32_t i = 0; p2[i]; i++) path[o++] = p2[i];
    path[o] = 0;
    int32_t fd = sc3(NR_open, (uint32_t)(uintptr_t)path, O_RDONLY, 0);
    if (fd < 0) return 0;
    char c = 0;
    int32_t n = sc3(NR_read, (uint32_t)fd, (uint32_t)(uintptr_t)&c, 1);
    sc1(NR_close, (uint32_t)fd);
    return (n == 1 && c == '1') ? 1 : 0;
}

static int32_t setup_port(int idx, const char *nic) {
    struct port_state *ps = &g_ports[idx];
    ps->nic = nic;

    /* 1. AF_PACKET raw socket */
    uint32_t a[6];
    a[0] = AF_PACKET; a[1] = SOCK_RAW; a[2] = ETH_P_ALL_BE;
    int32_t pfd = sockcall(SYS_SOCKET, a);
    if (pfd < 0) return -1;

    uint8_t ifr[40];
    memzero(ifr, sizeof(ifr));
    uint32_t nl = slen(nic);
    if (nl > 15) nl = 15;
    memcopy(ifr, nic, nl);
    if (sc3(NR_ioctl, (uint32_t)pfd, SIOCGIFINDEX, (uint32_t)(uintptr_t)ifr) < 0) {
        sc1(NR_close, (uint32_t)pfd);
        return -1;
    }
    int32_t ifindex = *(int32_t *)(ifr + 16);
    ps->ifindex = ifindex;

    struct sockaddr_ll sll;
    memzero(&sll, sizeof(sll));
    sll.sll_family = AF_PACKET;
    sll.sll_protocol = ETH_P_ALL_BE;
    sll.sll_ifindex = ifindex;
    a[0] = (uint32_t)pfd; a[1] = (uint32_t)(uintptr_t)&sll; a[2] = sizeof(sll);
    if (sockcall(SYS_BIND, a) < 0) {
        sc1(NR_close, (uint32_t)pfd);
        return -1;
    }

    /* Promiscuous mode */
    struct packet_mreq mreq;
    memzero(&mreq, sizeof(mreq));
    mreq.mr_ifindex = ifindex;
    mreq.mr_type = PACKET_MR_PROMISC;
    a[0] = (uint32_t)pfd; a[1] = SOL_PACKET; a[2] = PACKET_ADD_MEMBERSHIP;
    a[3] = (uint32_t)(uintptr_t)&mreq; a[4] = sizeof(mreq);
    sockcall(SYS_SETSOCKOPT, a);

    /* Enable PACKET_AUXDATA to recover Linux-stripped 802.1Q VLAN tags */
    int32_t one = 1;
    a[0] = (uint32_t)pfd; a[1] = SOL_PACKET; a[2] = PACKET_AUXDATA;
    a[3] = (uint32_t)(uintptr_t)&one; a[4] = sizeof(one);
    sockcall(SYS_SETSOCKOPT, a);

    /* 2. UDP socket bound to 127.0.0.1:(20000+idx) */
    a[0] = AF_INET; a[1] = SOCK_DGRAM; a[2] = 0;
    int32_t ufd = sockcall(SYS_SOCKET, a);
    if (ufd < 0) {
        sc1(NR_close, (uint32_t)pfd);
        return -1;
    }
    struct sockaddr_in laddr;
    memzero(&laddr, sizeof(laddr));
    laddr.sin_family = AF_INET;
    laddr.sin_port = htons16((uint16_t)(20000 + idx));
    laddr.sin_addr = htonl32(0x7F000001u);
    a[0] = (uint32_t)ufd; a[1] = (uint32_t)(uintptr_t)&laddr; a[2] = sizeof(laddr);
    if (sockcall(SYS_BIND, a) < 0) {
        sc1(NR_close, (uint32_t)pfd);
        sc1(NR_close, (uint32_t)ufd);
        return -1;
    }

    memzero(&ps->vrp_addr, sizeof(ps->vrp_addr));
    ps->vrp_addr.sin_family = AF_INET;
    ps->vrp_addr.sin_port = htons16((uint16_t)(10000 + idx));
    ps->vrp_addr.sin_addr = htonl32(0x7F000001u);

    ps->pkt_fd = pfd;
    ps->udp_fd = ufd;
    ps->carrier = read_carrier(nic);
    return 0;
}

static void handle_wire_rx(struct port_state *ps) {
    struct sockaddr_ll sll;
    struct iovec iov;
    struct msghdr msg;
    memzero(&sll, sizeof(sll));
    memzero(&msg, sizeof(msg));
    iov.iov_base = g_rxbuf;
    iov.iov_len = sizeof(g_rxbuf);
    msg.msg_name = &sll;
    msg.msg_namelen = sizeof(sll);
    msg.msg_iov = &iov;
    msg.msg_iovlen = 1;
    msg.msg_control = g_cmsg;
    msg.msg_controllen = sizeof(g_cmsg);

    uint32_t a[6];
    a[0] = (uint32_t)ps->pkt_fd; a[1] = (uint32_t)(uintptr_t)&msg; a[2] = 0;
    int32_t n = sockcall(SYS_RECVMSG, a);
    if (n < 14 || sll.sll_pkttype == PACKET_OUTGOING) return;

    /* Check PACKET_AUXDATA for kernel-stripped 802.1Q VLAN tag */
    int has_vlan = 0;
    uint16_t vlan_tci = 0;
    uint32_t off = 0;
    while (off + sizeof(struct cmsghdr) <= msg.msg_controllen) {
        struct cmsghdr *cm = (struct cmsghdr *)(g_cmsg + off);
        if (cm->cmsg_len < sizeof(struct cmsghdr)) break;
        if (cm->cmsg_level == SOL_PACKET && cm->cmsg_type == PACKET_AUXDATA &&
            cm->cmsg_len >= sizeof(struct cmsghdr) + sizeof(struct tpacket_auxdata)) {
            struct tpacket_auxdata *aux = (struct tpacket_auxdata *)(g_cmsg + off + sizeof(struct cmsghdr));
            if ((aux->tp_status & TP_STATUS_VLAN_VALID) && (aux->tp_vlan_tci & 0x0FFFu) != 0) {
                has_vlan = 1;
                vlan_tci = aux->tp_vlan_tci;
            }
        }
        uint32_t step = (cm->cmsg_len + 3u) & ~3u;
        if (step == 0 || off + step > msg.msg_controllen) break;
        off += step;
    }

    uint8_t *send_ptr = g_rxbuf;
    int32_t send_len = n;
    if (has_vlan && n + 4 <= (int32_t)sizeof(g_txbuf)) {
        memcopy(g_txbuf, g_rxbuf, 12);
        g_txbuf[12] = 0x81;
        g_txbuf[13] = 0x00;
        g_txbuf[14] = (uint8_t)(vlan_tci >> 8);
        g_txbuf[15] = (uint8_t)(vlan_tci & 0xFF);
        memcopy(g_txbuf + 16, g_rxbuf + 12, (uint32_t)(n - 12));
        send_ptr = g_txbuf;
        send_len = n + 4;
    }

    /* Pad short frames to IEEE 802.3 minimum (60B untagged, 64B 802.1Q tagged) */
    int32_t min_len = (send_ptr[12] == 0x81 && send_ptr[13] == 0x00) ? 64 : 60;
    if (send_len < min_len) {
        if (send_ptr != g_txbuf) {
            memcopy(g_txbuf, send_ptr, (uint32_t)send_len);
            send_ptr = g_txbuf;
        }
        memzero(send_ptr + send_len, (uint32_t)(min_len - send_len));
        send_len = min_len;
    }

    if (!ps->carrier) return;
    a[0] = (uint32_t)ps->udp_fd;
    a[1] = (uint32_t)(uintptr_t)send_ptr;
    a[2] = (uint32_t)send_len;
    a[3] = 0;
    a[4] = (uint32_t)(uintptr_t)&ps->vrp_addr;
    a[5] = sizeof(ps->vrp_addr);
    sockcall(SYS_SENDTO, a);
}

static void handle_vrp_tx(struct port_state *ps) {
    struct sockaddr_in from;
    uint32_t fromlen = sizeof(from);
    uint32_t a[6];
    a[0] = (uint32_t)ps->udp_fd;
    a[1] = (uint32_t)(uintptr_t)g_rxbuf;
    a[2] = sizeof(g_rxbuf);
    a[3] = 0;
    a[4] = (uint32_t)(uintptr_t)&from;
    a[5] = (uint32_t)(uintptr_t)&fromlen;
    int32_t n = sockcall(SYS_RECVFROM, a);
    if (n <= 0) return;

    /* 4-byte VRP carrier poll: 00 00 00 01 -> reply 00 00 00 02 if carrier is up */
    if (n == 4) {
        if (g_rxbuf[0] == 0 && g_rxbuf[1] == 0 && g_rxbuf[2] == 0 && g_rxbuf[3] == 1 && ps->carrier) {
            uint8_t reply[4] = {0, 0, 0, 2};
            a[0] = (uint32_t)ps->udp_fd;
            a[1] = (uint32_t)(uintptr_t)reply;
            a[2] = 4;
            a[3] = 0;
            a[4] = (uint32_t)(uintptr_t)&ps->vrp_addr;
            a[5] = sizeof(ps->vrp_addr);
            sockcall(SYS_SENDTO, a);
        }
        return;
    }

    if (n < 14 || !ps->carrier) return;
    a[0] = (uint32_t)ps->pkt_fd;
    a[1] = (uint32_t)(uintptr_t)g_rxbuf;
    a[2] = (uint32_t)n;
    a[3] = 0;
    sockcall(SYS_SEND, a);
}

__attribute__((used)) int c_main(int argc, char **argv) {
    int nports = argc - 1;
    if (nports < 1) return 1;
    if (nports > MAX_PORTS) nports = MAX_PORTS;

    int active = 0;
    for (int i = 0; i < nports; i++) {
        if (setup_port(active, argv[i + 1]) == 0) {
            g_pfds[active * 2].fd = g_ports[active].pkt_fd;
            g_pfds[active * 2].events = POLLIN;
            g_pfds[active * 2 + 1].fd = g_ports[active].udp_fd;
            g_pfds[active * 2 + 1].events = POLLIN;
            active++;
        }
    }
    if (active == 0) return 1;

    int32_t last_check = sc1(NR_time, 0);
    for (;;) {
        int32_t r = sc3(NR_poll, (uint32_t)(uintptr_t)g_pfds, (uint32_t)(active * 2), 500);
        int32_t now = sc1(NR_time, 0);
        if (now != last_check) {
            last_check = now;
            for (int i = 0; i < active; i++) {
                g_ports[i].carrier = read_carrier(g_ports[i].nic);
            }
        }
        if (r <= 0) continue;
        for (int i = 0; i < active; i++) {
            if (g_pfds[i * 2].revents & POLLIN) {
                handle_wire_rx(&g_ports[i]);
            }
            if (g_pfds[i * 2 + 1].revents & POLLIN) {
                handle_vrp_tx(&g_ports[i]);
            }
        }
    }
    return 0;
}

__attribute__((naked)) void _start(void) {
    __asm__ volatile(
        "pop %eax\n"        /* argc */
        "mov %esp, %ebx\n"  /* argv */
        "and $-16, %esp\n"
        "push %ebx\n"
        "push %eax\n"
        "call c_main\n"
        "mov %eax, %ebx\n"
        "mov $1, %eax\n"    /* NR_exit */
        "int $0x80\n"
    );
}
