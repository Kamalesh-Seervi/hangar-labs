package module

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/Kamalesh-Seervi/hanger-labs/internal/errdefs"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/fsutil"
	"github.com/Kamalesh-Seervi/hanger-labs/internal/retry"
)

// MaxManifestSize bounds downloaded manifests.
const MaxManifestSize = 32 << 20

// Fetcher downloads pinned remote manifests and caches them by digest.
type Fetcher struct {
	Client   *http.Client
	CacheDir string
}

// Fetch returns the content of url, verified against sha256Hex. Content is
// cached by digest, so each pinned version is downloaded once.
func (f *Fetcher) Fetch(ctx context.Context, url, sha256Hex string) ([]byte, error) {
	cached := filepath.Join(f.CacheDir, "manifests", sha256Hex)
	if data, err := os.ReadFile(cached); err == nil && digest(data) == sha256Hex { //nolint:gosec // path derived from a validated digest
		return data, nil
	}
	client := f.Client
	if client == nil {
		client = &http.Client{Timeout: 2 * time.Minute}
	}
	var data []byte
	err := retry.Do(ctx, retry.Policy{Initial: time.Second, Max: 8 * time.Second, MaxAttempts: 4}, func(ctx context.Context) error {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return retry.Permanent(err)
		}
		resp, err := client.Do(req)
		if err != nil {
			return errdefs.Wrap(errdefs.KindUnavailable, err)
		}
		defer resp.Body.Close()
		switch {
		case resp.StatusCode == http.StatusOK:
		case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500:
			return errdefs.Newf(errdefs.KindUnavailable, "GET %s: %s", url, resp.Status)
		default:
			return retry.Permanent(errdefs.Newf(errdefs.KindNotFound, "GET %s: %s", url, resp.Status))
		}
		data, err = io.ReadAll(io.LimitReader(resp.Body, MaxManifestSize+1))
		if err != nil {
			return errdefs.Wrap(errdefs.KindUnavailable, err)
		}
		if len(data) > MaxManifestSize {
			return retry.Permanent(fmt.Errorf("GET %s: larger than %d bytes", url, MaxManifestSize))
		}
		return nil
	})
	if err != nil {
		return nil, errdefs.WithHint(err, "check network or proxy access; manifests are cached after the first download")
	}
	if got := digest(data); got != sha256Hex {
		return nil, errdefs.WithHint(
			errdefs.Newf(errdefs.KindFailedPrecondition, "checksum mismatch for %s: got sha256 %s, want %s", url, got, sha256Hex),
			"the upstream file changed; the module pin must be updated (this protects you from tampered downloads)")
	}
	if err := fsutil.WriteFileAtomic(cached, data, 0o600); err != nil {
		return data, nil //nolint:nilerr // caching is an optimization; the verified content is still returned
	}
	return data, nil
}

func digest(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
