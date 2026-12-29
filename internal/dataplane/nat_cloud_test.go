package dataplane

import (
	"os/exec"
	"testing"
)

func TestNatCloudPortLifecycleAndForwards(t *testing.T) {
	if _, err := exec.LookPath("slirp4netns"); err != nil {
		t.Skip("slirp4netns unavailable")
	}
	p, err := NewNatCloudPort("test-nat", "172.30.250.0/24", 1500, t.TempDir())
	if err != nil {
		t.Fatalf("NewNatCloudPort: %v", err)
	}
	defer p.Close()

	meta := p.Meta()
	if meta["gateway"] != "172.30.250.2" || meta["dns"] != "172.30.250.3" || meta["dhcp_start"] != "172.30.250.15" {
		t.Fatalf("unexpected meta: %+v", meta)
	}

	fwd, err := p.AddForward("tcp", "0.0.0.0", 0, "172.30.250.15", 443)
	if err != nil {
		t.Fatalf("AddForward: %v", err)
	}
	if fwd.ID <= 0 || fwd.HostPort <= 0 {
		t.Fatalf("invalid forward: %+v", fwd)
	}
	list, err := p.ListForwards()
	if err != nil || len(list) != 1 || list[0].ID != fwd.ID {
		t.Fatalf("ListForwards: err=%v list=%+v", err, list)
	}
	if err := p.RemoveForward(fwd.ID); err != nil {
		t.Fatalf("RemoveForward: %v", err)
	}
	list, err = p.ListForwards()
	if err != nil || len(list) != 0 {
		t.Fatalf("expected empty list after remove, got err=%v list=%+v", err, list)
	}
}
