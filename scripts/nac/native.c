// S6730H-V2 V600R025C10SPC500 lab-only receive adapter.
#define _GNU_SOURCE
#include <dlfcn.h>
typedef unsigned char byte;
typedef int (*handler)(byte *,byte *,byte *);
static void *lookup(const char *symbol){
    void *p=dlsym(RTLD_NEXT,symbol);
    if(!p){
        void *h=dlopen("/opt/V600R025C10SPC500B679/vrpv8/module/libsfe.so",RTLD_NOW|RTLD_NOLOAD);
        if(h){ p=dlsym(h,symbol); dlclose(h); }
    }
    return p;
}
int SFE_EthNacProc(byte *frame,byte *port,byte *context){
    handler original=lookup("SFE_EthNacProc");
    if(!original) return -1;
    // Switch board, NAC enabled on the ingress port. Let the native
    // L2 module decide the packet action. Only 1 means continue.
    if(context[0x2d0a8]==2 && (port[0x68]&1)){
        handler process=lookup("SFE_NAC_ProcL2PortPacket");
        if(!process)return -1;
        int result=process(frame,port,context);
        return result==1?0:-1;
    }
    return original(frame,port,context);
}

#include <string.h>
typedef handler (*selector)(byte *, byte *, byte *);
typedef int (*copy_to_cpu)(byte *, unsigned, unsigned, byte *);
typedef void (*reason_mapper)(byte *, byte *, byte *);

enum { EAPOL_PROTOCOL = 0x25, EAPOL_REASON = 0x70, SWITCH_DOT1X = 0x601 };

// SFE calls this after parsing the Ethernet header. Copy the untagged
// EAPOL frame to VRP on authenticated ports, retaining the original
// selector for normal switching and L2 protocol tunneling.
handler SFE_EthGetMacMatchProtoFunc(byte *port, byte *frame, byte *context) {
    selector select_proto = lookup("SFE_EthGetMacMatchProtoFunc");
    if (!select_proto) return NULL;
    handler next = select_proto(port, frame, context);
    if (context[0x2d0a8] != 2 || !(port[0x68] & 1)) return next;
    const byte *ethernet;
    memcpy(&ethernet, frame + 16, sizeof(ethernet));
    if (ethernet && ethernet[12] == 0x88 && ethernet[13] == 0x8e) {
        copy_to_cpu send = lookup("SFE_ParallelToCp");
        if (send) send(frame, EAPOL_PROTOCOL, EAPOL_REASON, context);
    }
    return next;
}

// The switch's receive reason table lacks the legacy EAPOL entry.
// Translate only that protocol. VRP handles all EAP and AAA decisions.
void SFE_PIPE_SetReasonCode_Tbl(byte *rx, byte *hdr, byte *context) {
    reason_mapper original = lookup("SFE_PIPE_SetReasonCode_Tbl");
    if (original) original(rx, hdr, context);
    if (hdr[0x15] == EAPOL_REASON) {
        unsigned short reason = SWITCH_DOT1X;
        memcpy(rx + 6, &reason, sizeof(reason));
    }
}
