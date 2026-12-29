package ensppod

import (
	"os/exec"
	"strings"
	"testing"
)

// Exercise the embedded pod agent without booting QEMU or modifying guest disks.
func TestSwitchAgent(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 unavailable")
	}
	script := strings.Replace(podAgentScript, "APP = Path('/opt/ensp-appliance')", "APP = Path(temp.name)", 1)
	setup := `import tempfile
temp=tempfile.TemporaryDirectory()
from pathlib import Path
a=Path(temp.name)
(a/'model_ports.py').write_text('def generate(app, count): assert count==10')
(a/'sw-image.tar').touch()
`
	checks := `
mem=dict(HugePages_Total=1200,HugePages_Free=828,HugePages_Rsvd=0)
assert switch_reserve(mem,6)==576
mem['HugePages_Rsvd']=800
assert switch_reserve(mem,6)==1200
assert SW and P['board']=='TOR' and P['data_offset']==4
assert len(P['data_interfaces'])==12
assert P['external_interfaces']==['MEth0/0/0']+['GE1/0/%s'%i for i in range(1,11)]
for filename in ['board-ports.xml','apply-model.sh','sfe-board-12.xml','vpnf-ports-12.json','base_config-current.dat','apply-db.sh']+['model-'+x+'.conf' for x in ('unit','sfe','hpp','schema','db')]:
    (APP/filename).touch()
def mounts():
    obj=Namespace(get_container_vol_mounting_config=lambda *args: {'original':{}})
    setup_switch(obj)
    return obj.get_container_vol_mounting_config({},'TOR','d0')
assert len(mounts())==12
(APP/'libsvc_sfe_nac.so').touch()
try:
    mounts()
except RuntimeError as exc:
    assert 'adapter.so' in str(exc)
else:
    raise AssertionError("incomplete NAC image accepted")
(APP/'adapter.so').touch()
m=mounts()
assert 'original' in m
assert m[str(APP/'adapter.so')]==dict(bind='/ensp-nac.so',mode='ro')
assert m[str(APP/'libsvc_sfe_nac.so')]['bind']=='/usr/local/lib/libsvc_sfe_nac.so'
assert find_ne8000_slot_stub(5)==''
(APP/'pic-slots').mkdir()
(APP/'pic-slots'/'libdrv_basic_stub_slot5.so').touch()
assert find_ne8000_slot_stub(5).endswith('libdrv_basic_stub_slot5.so')
`
	cmd := exec.Command("python3", "-")
	cmd.Stdin = strings.NewReader("__name__='agent_test'\n" + setup + script + checks)
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, b)
	}
}
