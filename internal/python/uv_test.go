package python

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
)

// a .tar.gz laid out like a uv release: uv-<platform>/uvx and uv-<platform>/uv
func fakeTarGz(t *testing.T, uv string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, body := range map[string]string{"uv-x/uvx": "not uv", "uv-x/uv": uv} {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		tw.Write([]byte(body))
	}
	tw.Close()
	gz.Close()
	return buf.Bytes()
}

// serves body as this machine's uv release file and counts the downloads; the real URL and hash come back after the test
func fakeRelease(t *testing.T, body []byte, hash string) *atomic.Int32 {
	t.Helper()
	asset, err := uvAsset(runtime.GOOS, runtime.GOARCH)
	if err != nil {
		t.Skip(err)
	}
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/"+asset {
			http.NotFound(w, r)
			return
		}
		hits.Add(1)
		w.Write(body)
	}))
	t.Cleanup(srv.Close)

	oldURL, oldHash := uvReleaseURL, uvHashes[asset]
	uvReleaseURL, uvHashes[asset] = srv.URL+"/", hash
	t.Cleanup(func() { uvReleaseURL, uvHashes[asset] = oldURL, oldHash })
	return &hits
}

func sha(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func TestUVDownloadsOnceThenReusesIt(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake release is a .tar.gz")
	}
	archive := fakeTarGz(t, "#!/bin/sh\necho fake uv\n")
	hits := fakeRelease(t, archive, sha(archive))
	tools := t.TempDir()

	first, err := UV(context.Background(), tools)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(tools, "uv-0.14.0", "uv"); first != want {
		t.Errorf("path = %s, want %s", first, want)
	}
	if got, _ := os.ReadFile(first); string(got) != "#!/bin/sh\necho fake uv\n" {
		t.Errorf("unpacked %q, want the uv file, not uvx", got)
	}
	if info, _ := os.Stat(first); info.Mode()&0o100 == 0 {
		t.Errorf("uv mode = %v, want it runnable", info.Mode())
	}

	second, err := UV(context.Background(), tools)
	if err != nil || second != first {
		t.Fatalf("second call = %s, %v", second, err)
	}
	if n := hits.Load(); n != 1 {
		t.Errorf("downloaded %d times, want 1", n)
	}
	entries, _ := os.ReadDir(filepath.Dir(first))
	if len(entries) != 1 {
		t.Errorf("left behind %d files next to uv, want only uv", len(entries))
	}
}

func TestUVRefusesAWrongHash(t *testing.T) {
	archive := fakeTarGz(t, "swapped")
	fakeRelease(t, archive, strings.Repeat("0", 64))
	tools := t.TempDir()

	_, err := UV(context.Background(), tools)
	if err == nil || !strings.Contains(err.Error(), "sha256") {
		t.Fatalf("err = %v, want a sha256 mismatch", err)
	}
	entries, _ := os.ReadDir(filepath.Join(tools, "uv-0.14.0"))
	if len(entries) != 0 {
		t.Errorf("left %d files behind after a bad download", len(entries))
	}
}

func TestUVReportsAFailedDownload(t *testing.T) {
	fakeRelease(t, nil, "")
	uvReleaseURL += "missing/"
	if _, err := UV(context.Background(), t.TempDir()); err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("err = %v, want the 404", err)
	}
}

func TestUnpackUVFromZip(t *testing.T) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range map[string]string{"uvx.exe": "not uv", "uv.exe": "the real uv"} {
		w, _ := zw.Create(name)
		w.Write([]byte(body))
	}
	zw.Close()
	archive := filepath.Join(t.TempDir(), "uv.zip")
	os.WriteFile(archive, buf.Bytes(), 0o644)

	var out bytes.Buffer
	if err := unpackUV(archive, "uv-x86_64-pc-windows-msvc.zip", &out); err != nil {
		t.Fatal(err)
	}
	if out.String() != "the real uv" {
		t.Errorf("unpacked %q", out.String())
	}
}

func TestUnpackUVWithoutUVInIt(t *testing.T) {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	tw.WriteHeader(&tar.Header{Name: "uv-x/uvx", Mode: 0o755, Size: 1, Typeflag: tar.TypeReg})
	tw.Write([]byte("x"))
	tw.Close()
	gz.Close()
	archive := filepath.Join(t.TempDir(), "uv.tar.gz")
	os.WriteFile(archive, buf.Bytes(), 0o644)

	if err := unpackUV(archive, "uv-x86_64-unknown-linux-gnu.tar.gz", &bytes.Buffer{}); err == nil {
		t.Fatal("unpacked an archive with no uv in it")
	}
}

// every machine EdgeGrid builds for has a uv file name and a real sha256 for it
func TestUVHashesCoverEveryBuild(t *testing.T) {
	for _, goos := range []string{"linux", "darwin", "windows"} {
		for _, goarch := range []string{"amd64", "arm64"} {
			asset, err := uvAsset(goos, goarch)
			if err != nil {
				t.Errorf("%s/%s: %v", goos, goarch, err)
				continue
			}
			if h := uvHashes[asset]; len(h) != 64 || strings.Trim(h, "0123456789abcdef") != "" {
				t.Errorf("%s: sha256 %q isn't 64 hex characters", asset, h)
			}
		}
	}
	if _, err := uvAsset("linux", "386"); err == nil {
		t.Error("linux/386 got a uv file, but uv has no such build")
	}
}

// downloads the real uv from GitHub; run with EDGEGRID_NET_TESTS=1
func TestUVRealDownload(t *testing.T) {
	if os.Getenv("EDGEGRID_NET_TESTS") != "1" {
		t.Skip("set EDGEGRID_NET_TESTS=1 to download uv from GitHub")
	}
	uv, err := UV(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(uv, "--version").Output()
	if err != nil || !strings.Contains(string(out), "0.14.0") {
		t.Fatalf("uv --version = %q, %v", out, err)
	}
}
