//go:build ignore

#define _GNU_SOURCE
#include <dlfcn.h>
#include <stdint.h>
#include <stddef.h>

#define LIBSFE_PATH "/opt/V600R025C10SPC500B679/vrpv8/module/libsfe.so"

#define SFE_BOARD_S6730H_V2 0x02u
#define SFE_TBL_MAC_BUCKETS 0x24u
#define SFE_TBL_NAC_IUIB    0x59u
#define SFE_TB_TRUNK        0xFDu

struct sfe_list_node {
    struct sfe_list_node *next;
    struct sfe_list_node *prev;
};

static void *sfe_lookup(const char *name) {
    void *sym = dlsym(RTLD_NEXT, name);
    if (sym) {
        return sym;
    }
    void *h = dlopen(LIBSFE_PATH, RTLD_NOW | RTLD_NOLOAD);
    if (!h) {
        return NULL;
    }
    sym = dlsym(h, name);
    dlclose(h);
    return sym;
}

static void *sfe_lookup_cached(void **slot, const char *name) {
    void *fn = __atomic_load_n(slot, __ATOMIC_ACQUIRE);
    if (fn) {
        return fn;
    }
    fn = sfe_lookup(name);
    if (fn) {
        __atomic_store_n(slot, fn, __ATOMIC_RELEASE);
    }
    return fn;
}

typedef int (*fn_eth_nac_proc_t)(void *pkt, void *ipct, void *fwdCtx);
typedef int (*fn_nac_proc_l2_t)(void *pkt, void *ipct, void *fwdCtx);
typedef void *(*fn_get_mac_match_t)(void *ipct, void *pkt, void *fwdCtx);
typedef void (*fn_parallel_to_cp_t)(void *pkt, int p1, int p2, void *fwdCtx);
typedef void (*fn_set_reason_code_t)(void *a1, void *a2, void *a3);
typedef int (*fn_eth_access_t)(void *pkt, void *ipct, void *fwdCtx);
typedef int (*fn_avl_query_t)(uint32_t tblId, void *key, void *out, void *fwdCtx);
typedef int (*fn_linear_query_t)(uint32_t idx, uint32_t tblId, void **out, void *fwdCtx);
typedef void *(*fn_ivct_query_tbl_t)(uint8_t portId, uint16_t vid, void *fwdCtx);

/* The native IUIB check and MAC learning run synchronously on the
 * ingress thread. Never infer authorization solely from clear flags. */
static __thread void *accepted_pkt;
static void *g_orig_eth_nac_proc;
static void *g_nac_proc_l2;
static void *g_orig_get_mac_match;
static void *g_parallel_to_cp;
static void *g_orig_set_reason_code;
static void *g_orig_eth_access;
static void *g_avl_query;
static void *g_linear_query;
static void *g_ivct_query_tbl;

/* Preserve original S6730H-V2 NAC adapter hook #1:
 * Enable L2 port NAC enforcement on board type 0x02 (S6730H-V2). */
int SFE_EthNacProc(void *pkt, void *ipct, void *fwdCtx) {
    fn_eth_nac_proc_t orig = (fn_eth_nac_proc_t)sfe_lookup_cached(&g_orig_eth_nac_proc, "SFE_EthNacProc");
    if (!orig) {
        return -1;
    }
    if (fwdCtx && ipct &&
        *(const uint8_t *)((const uint8_t *)fwdCtx + 0x2d0a8) == SFE_BOARD_S6730H_V2 &&
        (*(const uint8_t *)((const uint8_t *)ipct + 0x68) & 0x01u) != 0) {
        fn_nac_proc_l2_t proc = (fn_nac_proc_l2_t)sfe_lookup_cached(&g_nac_proc_l2, "SFE_NAC_ProcL2PortPacket");
        if (!proc) {
            return -1;
        }
        int allowed = proc(pkt, ipct, fwdCtx) == 1;
        accepted_pkt = allowed ? pkt : NULL;
        return allowed ? 0 : -1;
    }
    return orig(pkt, ipct, fwdCtx);
}

/* Preserve original S6730H-V2 NAC adapter hook #2:
 * Punt EAPOL (EtherType 0x888e) to CP on NAC-enabled ports. */
void *SFE_EthGetMacMatchProtoFunc(void *ipct, void *pkt, void *fwdCtx) {
    fn_get_mac_match_t orig = (fn_get_mac_match_t)sfe_lookup_cached(&g_orig_get_mac_match, "SFE_EthGetMacMatchProtoFunc");
    if (!orig) {
        return NULL;
    }
    void *ret = orig(ipct, pkt, fwdCtx);
    if (fwdCtx && ipct && pkt &&
        *(const uint8_t *)((const uint8_t *)fwdCtx + 0x2d0a8) == SFE_BOARD_S6730H_V2 &&
        (*(const uint8_t *)((const uint8_t *)ipct + 0x68) & 0x01u) != 0) {
        const uint8_t *eth = *(const uint8_t *const *)((const uint8_t *)pkt + 0x10);
        if (eth && eth[12] == 0x88u && eth[13] == 0x8eu) {
            fn_parallel_to_cp_t punt = (fn_parallel_to_cp_t)sfe_lookup_cached(&g_parallel_to_cp, "SFE_ParallelToCp");
            if (punt) {
                punt(pkt, 0x25, 0x70, fwdCtx);
            }
        }
    }
    return ret;
}

/* Preserve original S6730H-V2 NAC adapter hook #3:
 * Map EAPOL CP punt reason 0x70 -> 0x601. */
void SFE_PIPE_SetReasonCode_Tbl(void *a1, void *a2, void *a3) {
    fn_set_reason_code_t orig = (fn_set_reason_code_t)sfe_lookup_cached(&g_orig_set_reason_code, "SFE_PIPE_SetReasonCode_Tbl");
    if (!orig) {
        return;
    }
    orig(a1, a2, a3);
    if (a1 && a2 && *(const uint8_t *)((const uint8_t *)a2 + 0x15) == 0x70u) {
        *(uint16_t *)((uint8_t *)a1 + 0x6) = 0x0601u;
    }
}

/* Inject the authorized VLAN before SFE_GetVlanTagNum. Updating only
 * the bridge VID after parsing leaves CPU-bound ARP in the port PVID. */
static void classify(void *pkt, void *ipct, void *fwdCtx) {
    const uint8_t *fctx = (const uint8_t *)fwdCtx;
    const uint8_t *p_ipct = (const uint8_t *)ipct;
    uint8_t *p_pkt = (uint8_t *)pkt;

    /* Only S6730H-V2 (0x02) + NAC-enabled port + untagged ingress frame. */
    if (fctx[0x2d0a8] != SFE_BOARD_S6730H_V2) {
        return;
    }
    if ((p_ipct[0x68] & 0x01u) == 0) {
        return;
    }
    if (p_pkt[0xe8] != 0) {
        return;
    }

    const uint8_t *eth = *(const uint8_t *const *)(p_pkt + 0x10);
    if (!eth || *(uint32_t *)(p_pkt + 0x20) < 14) {
        return;
    }
    /* Never alter EAPOL frames. */
    if (!((eth[12] == 8 && (eth[13] == 0 || eth[13] == 6)) || (eth[12] == 0x86 && eth[13] == 0xdd))) {
        return;
    }

    /* Verify srcMAC is an authenticated, non-dropped NAC user in IUIB (table 0x59). */
    fn_avl_query_t avl_query = (fn_avl_query_t)sfe_lookup_cached(&g_avl_query, "SFE_AvlTbl_QueryEntry");
    if (!avl_query) {
        return;
    }
    uint8_t iuib[16];
    for (int i = 0; i < 16; i++) {
        iuib[i] = 0;
    }
    for (int i = 0; i < 6; i++) {
        iuib[4 + i] = eth[6 + i];
    }
    iuib[10] = (uint8_t)((p_ipct[0x68] >> 2) & 0x01u);

    if (avl_query(SFE_TBL_NAC_IUIB, iuib, iuib, fwdCtx) != 0) {
        return;
    }
    if ((iuib[10] & 0x02u) == 0 || (iuib[10] & 0x0cu) != 0) {
        return;
    }

    /* Look up srcMAC's authenticated static MAC entry in SFE table 0x24. */
    fn_linear_query_t linear_query =
        (fn_linear_query_t)sfe_lookup_cached(&g_linear_query, "SFE_QueryLinearListEntry");
    fn_ivct_query_tbl_t ivct_query =
        (fn_ivct_query_tbl_t)sfe_lookup_cached(&g_ivct_query_tbl, "SFE_IvctQueryTable");
    if (!linear_query || !ivct_query) {
        return;
    }

    void *buckets_raw = NULL;
    if (linear_query(0, SFE_TBL_MAC_BUCKETS, &buckets_raw, fwdCtx) != 0 || !buckets_raw) {
        return;
    }

    uint32_t mac_hi = ((uint32_t)eth[6] << 24) | ((uint32_t)eth[7] << 16) |
                      ((uint32_t)eth[8] << 8) | (uint32_t)eth[9];
    uint16_t mac_lo = (uint16_t)(((uint16_t)eth[10] << 8) | (uint16_t)eth[11]);

    uint8_t want_tb;
    uint8_t want_tp;
    if ((*(const uint16_t *)(p_ipct + 0x14) & 0x0001u) != 0) {
        want_tb = SFE_TB_TRUNK;
        want_tp = (uint8_t)(*(const uint16_t *)(p_ipct + 0x16));
    } else {
        want_tb = p_pkt[0x4c];
        want_tp = p_pkt[0x4d];
    }

    struct sfe_list_node *heads = (struct sfe_list_node *)buckets_raw;

    uint8_t in_port = p_pkt[0x4d];

    for (uint32_t b = 0; b < 256u; b++) {
        struct sfe_list_node *head = &heads[b];
        struct sfe_list_node *cur = head->next;
        for (uint32_t steps = 0; cur && cur != head && steps < 4096u; cur = cur->next, steps++) {
            const uint8_t *ent = (const uint8_t *)cur - 0xe8;
            if (*(const uint32_t *)(ent + 0x00) != mac_hi) {
                continue;
            }
            if (*(const uint16_t *)(ent + 0x04) != mac_lo) {
                continue;
            }
            /* Static == 1 (authen MAC entry) */
            if ((*(const uint32_t *)(ent + 0x10) & 0x02u) == 0) {
                continue;
            }
            if (ent[0x12] != want_tb || ent[0x13] != want_tp) {
                continue;
            }
            uint16_t dyn_vid = *(const uint16_t *)(ent + 0x06);
            if (dyn_vid >= 1u && dyn_vid <= 4094u) {
                const uint8_t *ivct = (const uint8_t *)ivct_query(in_port, dyn_vid, fwdCtx);
                if (ivct && (ivct[0] & 0x01u) != 0) {
                    /* A VID in metadata alone leaves CPU-bound ARP in the PVID.
                     * Use the SFE packet-buffer helper so the CPU also sees the
                     * authorized VLAN. Native EVCT handles untagged egress. */
                    typedef int (*add_tag_t)(void *, uint16_t, uint16_t, void *);
                    static void *add_tag;
                    add_tag_t tag = (add_tag_t)sfe_lookup_cached(&add_tag, "SFE_EthAddVlanTag");
                    uint32_t *length = *(uint32_t **)(p_pkt + 8);
                    if (tag && length && *length >= 14 &&
                        *(uint16_t *)(p_pkt + 0x3c) >= 4 &&
                        tag(pkt, dyn_vid, 0x8100, fwdCtx) == 0) {
                        /* The helper updates the mbuf length only. */
                        *(uint32_t *)(p_pkt + 0x20) = *length;
                    }
                }
            }
            return;
        }
    }

    return;
}

int SFE_EthAccess(void *pkt, void *ipct, void *fwdCtx) {
    fn_eth_access_t orig = (fn_eth_access_t)sfe_lookup_cached(&g_orig_eth_access, "SFE_EthAccess");
    if (!orig) return -1;
    if (pkt && ipct && fwdCtx) classify(pkt, ipct, fwdCtx);
    void *previous = accepted_pkt;
    accepted_pkt = NULL;
    int rc = orig(pkt, ipct, fwdCtx);
    accepted_pkt = previous;
    return rc;
}

/* MAC learning consults the NAC result again. The native implementation
 * recognises board 0x11 only. Do not accept a lookup miss or a drop. */
int SFE_NAC_IsPktHitIuib(void *pkt, void *ipct, void *ctx) {
    static void *original;
    if (pkt && ipct && ctx &&
        ((uint8_t *)ctx)[0x2d0a8] == SFE_BOARD_S6730H_V2 &&
        (((uint8_t *)ipct)[0x68] & 1)) {
        return accepted_pkt == pkt && (((uint8_t *)pkt)[0x2ec] & 0x30) == 0;
    }
    fn_eth_nac_proc_t real = (fn_eth_nac_proc_t)sfe_lookup_cached(
        &original, "SFE_NAC_IsPktHitIuib");
    return real ? real(pkt, ipct, ctx) : 0;
}
