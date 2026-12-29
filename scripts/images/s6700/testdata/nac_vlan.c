// Synthetic SFE tables for the S6730H-V2 receive adapter.
#define dlsym test_lookup
#include "../s6700_nac_adapter.c"
#undef dlsym
#include <assert.h>
#include <string.h>

static uint8_t ctx[0x2d0a9], port[128], packet[1024], eth[64];
static struct sfe_list_node buckets[256];
static struct {
    uint8_t fields[0xe8];
    struct sfe_list_node link;
} entry;
static uint8_t iuib_flags = 2, enabled = 1;
static int tags;

static int update(void *pkt, void *ipct, void *context) { return 0; }

static int query(uint32_t table, void *key, void *out, void *context) {
    assert(table == 0x59 && !memcmp((uint8_t *)key + 4, eth + 6, 6));
    ((uint8_t *)out)[10] = iuib_flags;
    return 0;
}

static int linear(uint32_t index, uint32_t table, void **out, void *context) {
    assert(index == 0 && table == 0x24);
    *out = buckets;
    return 0;
}

static void *ivct(uint8_t input, uint16_t vid, void *context) {
    assert(input == 6 && vid == 14);
    return &enabled;
}

static int tag(void *pkt, uint16_t vid, uint16_t type, void *context) {
    assert(pkt == packet && vid == 14 && type == 0x8100);
    tags++;
    return 0;
}

void *test_lookup(void *handle, const char *name) {
    assert(!strcmp(name, "SFE_EthAddVlanTag"));
    return tag;
}

static void probe(int expected) {
    tags = 0;
    packet[0x50] = 1;
    uint8_t before = packet[0xe8];
    assert(SFE_EthAccess(packet, port, ctx) == 0);
    assert(tags == expected && packet[0x50] == 1);
    assert(packet[0xe8] == before);
    packet[0xe8] = 0;
}

int main(void) {
    g_orig_eth_access = update;
    g_avl_query = query;
    g_linear_query = linear;
    g_ivct_query_tbl = ivct;
    ctx[0x2d0a8] = 2;
    port[0x68] = port[0x14] = 1;
    port[0x16] = 2;
    packet[0x4d] = 6;
    packet[0x3c] = 32;
    uint32_t length = 42;
    *(uint32_t **)(packet + 8) = &length;
    *(uint32_t *)(packet + 0x20) = length;
    *(uint8_t **)(packet + 0x10) = eth;
    eth[6] = 0x52;
    eth[12] = 8;
    entry.fields[3] = 0x52;
    entry.fields[6] = 14;
    entry.fields[0x10] = 2;
    entry.fields[0x12] = 0xfd;
    entry.fields[0x13] = 2;
    buckets[255].next = &entry.link;
    entry.link.next = &buckets[255];
    assert(!SFE_NAC_IsPktHitIuib(packet, port, ctx));
    accepted_pkt = packet;
    assert(SFE_NAC_IsPktHitIuib(packet, port, ctx));
    packet[0x2ec] = 0x10; assert(!SFE_NAC_IsPktHitIuib(packet, port, ctx));
    packet[0x2ec] = 0x20; assert(!SFE_NAC_IsPktHitIuib(packet, port, ctx));
    packet[0x2ec] = 0;
    probe(1);
    packet[0xe8] = 1; probe(0);
    eth[12] = 0x88; eth[13] = 0x8e; probe(0);
    eth[12] = 0x81; eth[13] = 0; probe(0);
    eth[12] = 0x86; eth[13] = 0xdd; probe(1);
    eth[12] = 8; eth[13] = 6; probe(1);
    iuib_flags = 0; probe(0);
    iuib_flags = 6; probe(0);
    iuib_flags = 2; enabled = 0; probe(0);
    enabled = 1; port[0x16] = 3; probe(0);
    port[0x16] = 2; eth[11] = 1; probe(0);
    eth[11] = 0; entry.fields[0x10] = 0; probe(0);
    entry.fields[0x10] = 2; port[0x68] = 0; probe(0);
    return 0;
}
