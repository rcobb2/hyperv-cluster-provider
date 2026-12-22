package main

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
)

func TestRunWritesBothMirrorLayouts(t *testing.T) {
	dist, out := t.TempDir(), t.TempDir()
	zips := map[string][]byte{
		"terraform-provider-hyperv_0.1.0_linux_amd64.zip":  []byte("linux"),
		"terraform-provider-hyperv_0.1.0_darwin_arm64.zip": []byte("darwin"),
		"terraform-provider-hyperv_0.1.0_SHA256SUMS":       []byte("ignored"),
	}
	for n, b := range zips {
		if err := os.WriteFile(filepath.Join(dist, n), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := run(dist, out); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(out, hostname, namespace, ptype)
	var v versionDoc
	if err := readJSON(filepath.Join(dir, "0.1.0.json"), &v); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte("linux"))
	a, ok := v.Archives["linux_amd64"]
	if len(v.Archives) != 2 || !ok || a.URL != "terraform-provider-hyperv_0.1.0_linux_amd64.zip" || a.Hashes[0] != "zh:"+hex.EncodeToString(sum[:]) {
		t.Fatalf("version doc: %+v", v)
	}
	if _, err := os.Stat(filepath.Join(dir, a.URL)); err != nil {
		t.Fatalf("zip not copied next to the json (packed filesystem layout): %v", err)
	}

	// A second release is added; the first stays listed.
	dist2 := t.TempDir()
	if err := os.WriteFile(filepath.Join(dist2, "terraform-provider-hyperv_0.2.0_linux_amd64.zip"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := run(dist2, out); err != nil {
		t.Fatal(err)
	}
	var idx indexDoc
	if err := readJSON(filepath.Join(dir, "index.json"), &idx); err != nil {
		t.Fatal(err)
	}
	if _, ok := idx.Versions["0.1.0"]; !ok || len(idx.Versions) != 2 {
		t.Fatalf("index: %+v", idx)
	}
}

func TestRunNoArchives(t *testing.T) {
	if err := run(t.TempDir(), t.TempDir()); err == nil {
		t.Fatal("want an error when dist has no provider zips")
	}
}
