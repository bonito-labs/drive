package main

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestDistributionManifest(t *testing.T) {
	const version = "1.2.3+build.4"
	const windows = "bonito_" + version + "_windows_amd64.zip"
	created := time.Unix(1700000000, 0).UTC()
	sum := func(name string) string {
		return fmt.Sprintf("%x  %s\n", sha256.Sum256([]byte(name)), name)
	}
	archives := sum("bonito_"+version+"_linux_amd64.tar.gz") + sum(windows)
	for _, repo := range []string{"", "example/bonito"} {
		doc, err := spdx(nil, version, created, archives, repo)
		if err != nil {
			t.Fatal(err)
		}
		// The release script adds the other files after generating the SBOM.
		final := archives + sum("bonito_"+version+".spdx.json") + sum("install.sh")
		if repo != "" {
			final += sum("bonito.rb")
		}
		again, err := spdx(nil, version, created, final, repo)
		if err != nil || !reflect.DeepEqual(doc, again) {
			t.Errorf("repository %q: rebuilding from the distributed checksums changed the SBOM: %v", repo, err)
		}
		want := fmt.Sprintf("-%x", sha256.Sum256([]byte(archives)))
		if !strings.HasSuffix(doc.DocumentNamespace, want) {
			t.Errorf("archive namespace changed: %q", doc.DocumentNamespace)
		}
	}
	for _, bad := range []string{
		sum("install.sh"), archives + sum(windows), archives + "bad  install.sh\n",
		archives + sum("bonito_1.2.2_windows_amd64.zip"),
	} {
		if _, err := spdx(nil, version, created, bad, ""); err == nil {
			t.Errorf("accepted invalid checksums %q", bad)
		}
	}
}

func TestWindowsOnlyNotice(t *testing.T) {
	root := fakeModule(t, map[string]string{
		"cmd/app/native_windows.go": "package main\nimport _ \"example.com/dep/windows\"\n",
		"dep/windows/extra.go":      "package windows\n",
		"dep/windows/NOTICE":        "Windows component\r\n",
	})
	t.Setenv("GOFLAGS", "-mod=mod")
	t.Setenv("GOWORK", "off")
	for _, targets := range []string{"linux/amd64", releaseTargets} {
		parts, err := collect(root, "./cmd/app", strings.Split(targets, ","))
		if err != nil {
			t.Fatal(err)
		}
		got := bytes.Contains(render(parts), []byte("windows/NOTICE\n\nWindows component\n"))
		if got != (targets == releaseTargets) {
			t.Errorf("targets %s: Windows notice present = %t", targets, got)
		}
	}
}
