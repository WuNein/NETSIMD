package template

import (
	"os"
	"path/filepath"
	"testing"
)

func TestContainerYAML(t *testing.T) {
	dir := t.TempDir()
	for id, image := range map[string]string{"alpine-host": "lab/alpine:1", "empty": ""} {
		if err := os.WriteFile(filepath.Join(dir, id+".yml"), []byte("type: container\nram: 96\ndocker_image: "+image+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	r, err := NewRegistry(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	a, ok := r.Get("alpine-host")
	if !ok || !a.Ready || a.RAM != 96 || a.DockerImage != "lab/alpine:1" || a.QemuNIC != "" {
		t.Fatalf("bad override %+v", a)
	}
	if e, ok := r.Get("empty"); !ok || e.Ready {
		t.Fatal("empty container image")
	}
	if u, ok := r.Get("ubuntu-host"); !ok || !u.Ready {
		t.Fatal("missing built-in fallback")
	}
}
