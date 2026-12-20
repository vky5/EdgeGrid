package python

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
)

// the uv release every node uses, so the same requirements.txt builds the same env everywhere
const uvVersion = "0.14.0"

// where uv's release files are downloaded from; tests point it at a local server
var uvReleaseURL = "https://github.com/astral-sh/uv/releases/download/" + uvVersion + "/"

// the sha256 of each uv 0.14.0 release file, from the .sha256 file next to it on the release page and GitHub's own digest
// a download that doesn't match is thrown away, so a swapped file on the server never runs here
var uvHashes = map[string]string{
	"uv-x86_64-unknown-linux-gnu.tar.gz":  "5ef099434875a9c9178db4c6d058b829f9b0619aaf9258ee38dec848acc216b9",
	"uv-aarch64-unknown-linux-gnu.tar.gz": "8c02faed8eca1fba99194a9ee56c4795ff78d894bb28559cc2898257d7a88fef",
	"uv-x86_64-apple-darwin.tar.gz":       "07fdb9ee2c47f75a690aa112499a47795d16f4d4c6003e1fb039d129a7f75f45",
	"uv-aarch64-apple-darwin.tar.gz":      "9f29a3f22aff771cb5695eb5e3f77e359177e6d09ea0278b0aa3928ec6b63fb1",
	"uv-x86_64-pc-windows-msvc.zip":       "4599e5fcab7f4eb1c1524c2ead0a95f825971b5d32015cdc22477193b4b7e27f",
	"uv-aarch64-pc-windows-msvc.zip":      "8499027486706f43a068b484e8ff22cc2eafe84d9207da46de848832544ff404",
}

// the most a uv release file may be, 200 MB, so a bad server can't fill the disk; 0.14.0 is about 20 MB
const maxUVDownload = 200 << 20

// the uv release file for a machine
//
//	linux, amd64    → uv-x86_64-unknown-linux-gnu.tar.gz
//	darwin, arm64   → uv-aarch64-apple-darwin.tar.gz
//	windows, amd64  → uv-x86_64-pc-windows-msvc.zip
//	linux, 386      → `python env: no uv build for linux/386`
func uvAsset(goos, goarch string) (string, error) {
	arch := map[string]string{"amd64": "x86_64", "arm64": "aarch64"}[goarch]
	system := map[string]string{
		"linux":   "unknown-linux-gnu.tar.gz",
		"darwin":  "apple-darwin.tar.gz",
		"windows": "pc-windows-msvc.zip",
	}[goos]
	if arch == "" || system == "" {
		return "", fmt.Errorf("python env: no uv build for %s/%s", goos, goarch)
	}
	return "uv-" + arch + "-" + system, nil
}

// the uv program's file name on this machine: uv, or uv.exe on Windows
func uvFileName() string {
	if runtime.GOOS == "windows" {
		return "uv.exe"
	}
	return "uv"
}

// the path of EdgeGrid's own uv under toolsDir, downloading it the first time
//
//	first call     → downloads uv-x86_64-unknown-linux-gnu.tar.gz, checks its sha256, unpacks
//	                 <toolsDir>/uv-0.14.0/uv and returns that path
//	later calls    → the same path, nothing downloaded
//	hash mismatch  → `python env: uv-….tar.gz has sha256 1f…, want 5e…`; nothing is left in toolsDir
func UV(ctx context.Context, toolsDir string) (string, error) {
	dir := filepath.Join(toolsDir, "uv-"+uvVersion)
	uvPath := filepath.Join(dir, uvFileName())
	if _, err := os.Stat(uvPath); err == nil {
		return uvPath, nil
	}
	asset, err := uvAsset(runtime.GOOS, runtime.GOARCH)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("python env: %w", err)
	}

	archive, err := downloadUV(ctx, asset, dir)
	if err != nil {
		return "", err
	}
	defer os.Remove(archive)

	// unpacked next to its final place and renamed in, so a crash never leaves half a uv at uvPath
	tmp, err := os.CreateTemp(dir, "uv-*.tmp")
	if err != nil {
		return "", fmt.Errorf("python env: %w", err)
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath) // fails harmlessly once renamed
	err = unpackUV(archive, asset, tmp)
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return "", err
	}
	if err := os.Chmod(tmpPath, 0o755); err != nil {
		return "", fmt.Errorf("python env: %w", err)
	}
	if err := os.Rename(tmpPath, uvPath); err != nil {
		// another profile on this machine may have put it there first; Windows won't rename over it
		if _, statErr := os.Stat(uvPath); statErr == nil {
			return uvPath, nil
		}
		return "", fmt.Errorf("python env: %w", err)
	}
	return uvPath, nil
}

// downloads a uv release file into dir and checks it against uvHashes, returning the temp file's path
func downloadUV(ctx context.Context, asset, dir string) (string, error) {
	want, ok := uvHashes[asset]
	if !ok {
		return "", fmt.Errorf("python env: no known sha256 for %s", asset)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, uvReleaseURL+asset, nil)
	if err != nil {
		return "", fmt.Errorf("python env: %w", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("python env: downloading uv: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("python env: downloading %s: %s", asset, resp.Status)
	}

	f, err := os.CreateTemp(dir, "download-*.tmp")
	if err != nil {
		return "", fmt.Errorf("python env: %w", err)
	}
	keep := false
	defer func() {
		if !keep {
			os.Remove(f.Name())
		}
	}()
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(resp.Body, maxUVDownload+1))
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return "", fmt.Errorf("python env: downloading %s: %w", asset, err)
	}
	if n > maxUVDownload {
		return "", fmt.Errorf("python env: %s is bigger than %d MB", asset, maxUVDownload>>20)
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != want {
		return "", fmt.Errorf("python env: %s has sha256 %s, want %s", asset, got, want)
	}
	keep = true
	return f.Name(), nil
}

// copies the uv program out of a downloaded release file into out
// .tar.gz holds uv-x86_64-unknown-linux-gnu/uv; .zip holds uv.exe; only that one file is read
func unpackUV(archive, asset string, out io.Writer) error {
	if strings.HasSuffix(asset, ".zip") {
		return unpackUVZip(archive, out)
	}
	return unpackUVTarGz(archive, out)
}

func unpackUVTarGz(archive string, out io.Writer) error {
	f, err := os.Open(archive)
	if err != nil {
		return fmt.Errorf("python env: %w", err)
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("python env: unpacking uv: %w", err)
	}
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return errors.New("python env: no uv program in the download")
		}
		if err != nil {
			return fmt.Errorf("python env: unpacking uv: %w", err)
		}
		if hdr.Typeflag == tar.TypeReg && path.Base(hdr.Name) == "uv" {
			if _, err := io.Copy(out, io.LimitReader(tr, maxUVDownload)); err != nil {
				return fmt.Errorf("python env: unpacking uv: %w", err)
			}
			return nil
		}
	}
}

func unpackUVZip(archive string, out io.Writer) error {
	zr, err := zip.OpenReader(archive)
	if err != nil {
		return fmt.Errorf("python env: unpacking uv: %w", err)
	}
	defer zr.Close()
	for _, zf := range zr.File {
		if path.Base(zf.Name) != "uv.exe" {
			continue
		}
		rc, err := zf.Open()
		if err != nil {
			return fmt.Errorf("python env: unpacking uv: %w", err)
		}
		defer rc.Close()
		if _, err := io.Copy(out, io.LimitReader(rc, maxUVDownload)); err != nil {
			return fmt.Errorf("python env: unpacking uv: %w", err)
		}
		return nil
	}
	return errors.New("python env: no uv program in the download")
}
