package qemu

import (
	"fmt"
	"netsim/internal/template"
	"strings"
	"testing"
)

func TestHCLConsoleAndMultiFunction(t *testing.T) {
	tpl := &template.Template{PCIMode: "multifunction", QemuNIC: "e1000", QemuOptions: "-device pcnet -serial null -serial stdio -monitor none"}
	vm := Instance{cfg: InstanceConfig{Template: tpl, NICs: make([]NICBinding, 55)}}
	for n := range vm.cfg.NICs {
		vm.cfg.NICs[n].Index = n
	}
	args := strings.Join(vm.buildArgs(false), " ")
	if !strings.Contains(args, "-serial null") || !strings.Contains(args, "-chardev socket,id=netsimconsole,") || strings.Index(args, "-serial null") > strings.Index(args, "-serial chardev:") || !strings.Contains(args, "-serial chardev:netsimconsole") || strings.Contains(args, "stdio") {
		t.Fatal("incorrect console mapping")
	}
	for i := 0; i < 55; i++ {
		addr := fmt.Sprintf(",addr=0x%x.%d", 4+i/8, i%8)
		if strings.Count(args, addr) != 1 || strings.Contains(args, addr+",multifunction=on") != (i%8 == 0) {
			t.Fatal(addr)
		}
	}
	tpl.PCIMode = ""
	tpl.QemuOptions = "-serial mon:stdio"
	args = strings.Join(vm.buildArgs(false), " ")
	if strings.Contains(args, ",addr=") || strings.Count(args, "-serial ") != 1 || !strings.Contains(args, "-serial chardev:serial0") {
		t.Fatal("regular template changed")
	}
}
