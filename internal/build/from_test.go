package build

import (
	"strings"
	"testing"
)

func TestValidFrom(t *testing.T) {
	digest := "sha256:" + strings.Repeat("ab", 32)
	for _, ref := range []string{
		"nginx",
		"nginx:1.27",
		"library/nginx:1.27-alpine",
		"docker.io/library/busybox@" + digest,
		"busybox:1.37@" + digest,
		"ghcr.io/acme/app:1.2",
		"registry.example.com:5000/team/app:v2",
		"postgres:17",
	} {
		if err := ValidFrom(ref); err != nil {
			t.Errorf("%s refused: %v", ref, err)
		}
	}
	for _, ref := range []string{
		"",
		"scratch",
		"$IMAGE",
		"nginx:${TAG}",
		"oci-archive:/tmp/x.tar",
		"containers-storage:nginx",
		"docker-archive:/x",
		"dir:/var/lib",
		"docker://nginx",
		"localhost/app:1",
		"localhost:5000/app:1",
		"127.0.0.1:5000/app",
		"10.0.0.1/app",
		"[::1]:5000/app",
		"Nginx",
		"nginx:1 AS x",
		"nginx\nRUN id",
		"nginx@sha256:abc",
		"ghcr.io/acme/app:" + strings.Repeat("a", 129),
		strings.Repeat("a", MaxFromBytes+1),
	} {
		if err := ValidFrom(ref); err == nil {
			t.Errorf("%q accepted", ref)
		} else if strings.Contains(err.Error(), "Dockerfile") {
			t.Errorf("%q: the message speaks of a Dockerfile: %v", ref, err)
		}
	}
	if PinnedDigest("busybox@"+digest) != digest || PinnedDigest("busybox:1") != "" {
		t.Error("PinnedDigest")
	}
}

func TestSpecFrom(t *testing.T) {
	ok := Spec{ID: 1, Site: "a", Image: "node-22", Kind: KindImage, From: "nginx:1.27"}
	if err := ok.Validate(); err != nil || !ok.FromImage() {
		t.Fatalf("%v", err)
	}
	if strings.Contains(ok.String(), "nginx") {
		t.Errorf("String shows the image: %s", ok)
	}
	for name, s := range map[string]Spec{
		"files":      {ID: 1, Site: "a", Image: "node-22", Command: "x", Output: ".", From: "nginx"},
		"preset":     {ID: 1, Site: "a", Image: "node-22", Kind: KindImage, From: "nginx", Preset: PresetAstro},
		"folder":     {ID: 1, Site: "a", Image: "node-22", Kind: KindImage, From: "nginx", Folder: "web"},
		"dockerfile": {ID: 1, Site: "a", Image: "node-22", Kind: KindImage, From: "nginx", Dockerfile: "Dockerfile"},
		"variables":  {ID: 1, Site: "a", Image: "node-22", Kind: KindImage, From: "nginx", Env: map[string]string{"A": "b"}},
		"local":      {ID: 1, Site: "a", Image: "node-22", Kind: KindImage, From: "oci-archive:/x"},
	} {
		if s.Validate() == nil {
			t.Errorf("%s accepted", name)
		}
	}
}
