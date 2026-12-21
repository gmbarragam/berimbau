package upgrade

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"berimbau/internal/atomicfile"
)

// DefaultReleaseURL is the directory the latest release is served from.
const DefaultReleaseURL = "https://github.com/gmbarragam/berimbau/releases/latest/download"

const (
	maxArchive = 200 << 20 // bytes of archive held in memory
	maxBinary  = 500 << 20 // bytes extracted from it
)

var releaseVersionRE = regexp.MustCompile(`^berimbau (\S+) \(commit (\S+)\)$`)

// releaseBase is the release directory url names, "" being the latest GitHub release.
func releaseBase(url string) string {
	if base := strings.TrimRight(url, "/"); base != "" {
		return base
	}
	return DefaultReleaseURL
}

// fromRelease downloads the latest release for this OS and CPU, checks it against
// checksums.txt before extracting anything, and renames it over Installed.
func fromRelease(ctx context.Context, opts Options, out io.Writer) (res Result, err error) {
	base := releaseBase(opts.ReleaseURL)
	name := fmt.Sprintf("berimbau_%s_%s.tar.gz", runtime.GOOS, runtime.GOARCH)
	client := &http.Client{Timeout: 5 * time.Minute}
	fmt.Fprintf(out, "downloading %s/%s\n", base, name)
	sums, err := fetch(ctx, client, base+"/checksums.txt", 1<<20)
	if err != nil {
		return res, err
	}
	want := ""
	for _, line := range strings.Split(string(sums), "\n") {
		f := strings.Fields(line)
		if len(f) == 2 && strings.TrimPrefix(f[1], "*") == name {
			want = strings.ToLower(f[0])
			break
		}
	}
	if want == "" {
		return res, fmt.Errorf("checksums.txt has no line for %s", name)
	}
	archive, err := fetch(ctx, client, base+"/"+name, maxArchive)
	if err != nil {
		return res, err
	}
	sum := sha256.Sum256(archive)
	if hex.EncodeToString(sum[:]) != want {
		return res, fmt.Errorf("checksum mismatch for %s", name)
	}

	tmp := filepath.Join(filepath.Dir(opts.Installed), fmt.Sprintf(".berimbau-upgrade-%d", os.Getpid()))
	defer func() {
		if err != nil {
			os.Remove(tmp)
		}
	}()
	if err = extract(archive, tmp); err != nil {
		return res, err
	}
	got, err := exec.CommandContext(ctx, tmp, "version").Output()
	if err != nil {
		return res, fmt.Errorf("the downloaded build does not run: %w", err)
	}
	line := strings.TrimSpace(string(got))
	if opts.Current != "" && line == opts.Current {
		os.Remove(tmp)
		fmt.Fprintf(out, "already on %s: nothing changed\n", line)
		return Result{Current: true}, nil
	}
	m := releaseVersionRE.FindStringSubmatch(line)
	if m == nil {
		return res, fmt.Errorf("the downloaded build does not run: its version says %q", line)
	}
	if err = atomicfile.Replace(tmp, opts.Installed); err != nil {
		return res, err
	}
	return Result{Version: m[1], Commit: m[2], Installed: opts.Installed}, nil
}

// fetch GETs url and returns at most limit bytes; a status other than 200 is an error.
func fetch(ctx context.Context, client *http.Client, url string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("get %s: %w", url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("get %s: status %s", url, resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("get %s: %w", url, err)
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("get %s: more than %d bytes", url, limit)
	}
	return data, nil
}

// extract writes the regular entry `berimbau` of the tar.gz to dst, mode 0o755.
func extract(archive []byte, dst string) error {
	zr, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return fmt.Errorf("the archive is not a tar.gz: %w", err)
	}
	tr := tar.NewReader(zr)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return errors.New("the archive has no `berimbau` entry")
		}
		if err != nil {
			return fmt.Errorf("the archive is not a tar.gz: %w", err)
		}
		if h.Typeflag != tar.TypeReg || strings.TrimPrefix(h.Name, "./") != "berimbau" {
			continue
		}
		f, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o755)
		if err != nil {
			return err
		}
		n, err := io.Copy(f, io.LimitReader(tr, maxBinary+1))
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err == nil && n > maxBinary {
			err = errors.New("the `berimbau` entry is too large")
		}
		if err == nil {
			err = os.Chmod(dst, 0o755)
		}
		if err != nil {
			os.Remove(dst)
		}
		return err
	}
}
