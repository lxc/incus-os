package providers

import (
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"time"
)

const (
	// downloadChunkSize is how much is read from the network between progress updates.
	downloadChunkSize = 4 * 1024 * 1024

	// downloadMaxStalledAttempts is how many retries in a row may make no
	// progress before a download is given up. Attempts that move the offset
	// forward reset the counter, so a slow but working link is never cut off.
	downloadMaxStalledAttempts = 5

	// downloadMaxBackoff caps the wait between two attempts.
	downloadMaxBackoff = 30 * time.Second

	// decompressMaxSize bounds the decompressed asset size, so a gzip
	// bomb cannot fill the disk.
	decompressMaxSize = 8 * 1024 * 1024 * 1024
)

// downloadInitialBackoff is the wait before the first retry.
const downloadInitialBackoff = time.Second

// retryableError marks a download failure that is worth retrying.
type retryableError struct {
	err error
}

func (e retryableError) Error() string {
	if e.err == nil {
		return "retryable download error"
	}

	return e.err.Error()
}
func (e retryableError) Unwrap() error { return e.err }

// downloadAsset fetches a gzipped asset and decompresses it into target.
//
// The compressed stream is written to <target>.part and kept across attempts,
// so an interrupted download resumes instead of starting over. Only once the
// whole stream is on disk and its sha256 matches expectedSHA256 is it
// decompressed into target.
func downloadAsset(ctx context.Context, osName string, osVersion string, client *http.Client, assetURL string, expectedSHA256 string, target string, progressFunc func(float64)) error {
	// Remove the target file, if it exists. If we don't, truncating the existing file causes spurious
	// kernel log messages about verity device-mapper corrupted data blocks for sysext images.
	err := os.Remove(target)
	if err != nil && !os.IsNotExist(err) {
		return err
	}

	part := target + ".part"

	err = fetchAsset(ctx, osName, osVersion, client, assetURL, expectedSHA256, part, progressFunc)
	if err != nil {
		return err
	}

	err = decompressAsset(part, target)
	if err != nil {
		return err
	}

	err = os.Remove(part)
	if err != nil && !os.IsNotExist(err) {
		slog.WarnContext(ctx, "Failed to remove download part file", "path", part, "err", err)
	}

	if progressFunc != nil {
		progressFunc(1.0)
	}

	return nil
}

// fetchAsset downloads assetURL into part, resuming from the bytes already on
// disk and retrying transient failures.
func fetchAsset(ctx context.Context, osName string, osVersion string, client *http.Client, assetURL string, expectedSHA256 string, part string, progressFunc func(float64)) error {
	backoff := downloadInitialBackoff
	stalled := 0

	for attempt := 1; ; attempt++ {
		before, _ := partSize(part)

		err := fetchAssetAttempt(ctx, osName, osVersion, client, assetURL, expectedSHA256, part, progressFunc)
		if err == nil {
			return nil
		}

		if ctx.Err() != nil {
			return ctx.Err()
		}

		if !isRetryableDownloadError(err) {
			return err
		}

		after, _ := partSize(part)
		if after > before {
			stalled = 0
		} else {
			stalled++
		}

		if stalled >= downloadMaxStalledAttempts {
			return fmt.Errorf("gave up after %d attempts without progress: %w", attempt, err)
		}

		slog.WarnContext(ctx, "Asset download failed, retrying", "url", assetURL, "attempt", attempt, "backoff", backoff, "stalled", stalled, "err", err)

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(backoff):
		}

		backoff = min(backoff*2, downloadMaxBackoff)
	}
}

// fetchAssetAttempt performs one GET, appending to part from where it left off.
func fetchAssetAttempt(ctx context.Context, osName string, osVersion string, client *http.Client, assetURL string, expectedSHA256 string, part string, progressFunc func(float64)) error {
	offset, err := partSize(part)
	if err != nil {
		return err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, assetURL, nil)
	if err != nil {
		return err
	}

	req.Header.Set("User-Agent", osName+"/"+osVersion)

	if offset > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", offset))
	}

	resp, err := client.Do(req)
	if err != nil {
		return retryableError{err}
	}

	defer resp.Body.Close()

	writeOffset := offset
	truncate := false
	totalSize := resp.ContentLength

	switch resp.StatusCode {
	case http.StatusOK:
		// The server sent the whole asset, either because no Range was
		// requested or because it does not support ranges. Start over.
		writeOffset = 0
		truncate = true
	case http.StatusPartialContent:
		// Resuming: append after the bytes already on disk.
		totalSize = offset + resp.ContentLength
	case http.StatusRequestedRangeNotSatisfiable:
		// The part file is already at least as large as the asset. Let the
		// sha256 check below decide whether it is usable.
		return verifyAsset(part, expectedSHA256)
	default:
		if resp.StatusCode >= 500 {
			return retryableError{fmt.Errorf("unexpected HTTP status: %s", resp.Status)}
		}

		return fmt.Errorf("unexpected HTTP status: %s", resp.Status)
	}

	flags := os.O_WRONLY | os.O_CREATE
	if truncate {
		flags |= os.O_TRUNC
	}

	fd, err := os.OpenFile(part, flags, 0o600)
	if err != nil {
		return err
	}

	_, err = fd.Seek(writeOffset, io.SeekStart)
	if err != nil {
		_ = fd.Close()

		return err
	}

	err = copyWithProgress(ctx, fd, resp.Body, writeOffset, totalSize, progressFunc)
	closeErr := fd.Close()

	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}

		return retryableError{err}
	}

	if closeErr != nil {
		return closeErr
	}

	return verifyAsset(part, expectedSHA256)
}

// copyWithProgress copies src into dst, reporting the fraction of the asset
// already on disk.
func copyWithProgress(ctx context.Context, dst io.Writer, src io.Reader, offset int64, total int64, progressFunc func(float64)) error {
	written := int64(0)

	for {
		n, err := io.CopyN(dst, src, downloadChunkSize)
		written += n

		if progressFunc != nil && total > 0 {
			progressFunc(float64(offset+written) / float64(total))
		}

		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}

			return fmt.Errorf("io.CopyN() error: %w", err)
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
	}
}

// verifyAsset checks the sha256 of part, dropping the file if it does not match
// so the next attempt starts from zero.
func verifyAsset(part string, expectedSHA256 string) error {
	if expectedSHA256 == "" {
		return nil
	}

	fd, err := os.Open(part)
	if err != nil {
		return err
	}

	defer fd.Close()

	h := sha256.New()

	_, err = io.Copy(h, fd)
	if err != nil {
		return retryableError{err}
	}

	if hex.EncodeToString(h.Sum(nil)) == expectedSHA256 {
		return nil
	}

	// The bytes on disk do not match the expected asset. Retrying would only
	// fetch the same wrong bytes again, so drop the part file and give up.
	_ = os.Remove(part)

	return fmt.Errorf("sha256 mismatch for file %s", part)
}

// decompressAsset expands the gzipped part file into target.
func decompressAsset(part string, target string) error {
	fd, err := os.Open(part)
	if err != nil {
		return err
	}

	defer fd.Close()

	gz, err := gzip.NewReader(fd)
	if err != nil {
		return fmt.Errorf("gzip error reading %s: %w", part, err)
	}

	defer gz.Close()

	tmp := target + ".tmp"

	out, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}

	// Bound the decompressed size: a gzip bomb would otherwise fill the disk.
	_, err = io.Copy(out, io.LimitReader(gz, decompressMaxSize))
	syncErr := out.Sync()
	closeErr := out.Close()

	if err != nil {
		_ = os.Remove(tmp)

		return fmt.Errorf("decompressing %s: %w", part, err)
	}

	if syncErr != nil {
		_ = os.Remove(tmp)

		return syncErr
	}

	if closeErr != nil {
		_ = os.Remove(tmp)

		return closeErr
	}

	err = os.Rename(tmp, target)
	if err != nil {
		_ = os.Remove(tmp)

		return err
	}

	return nil
}

// partSize returns the size of the partial download, or 0 if it does not exist.
func partSize(part string) (int64, error) {
	info, err := os.Stat(part)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}

		return 0, err
	}

	return info.Size(), nil
}

// isRetryableDownloadError reports whether err is worth retrying.
func isRetryableDownloadError(err error) bool {
	var re retryableError

	return errors.As(err, &re)
}

// tryRequest attempts the request multiple times over 5s.
func tryRequest(client *http.Client, req *http.Request) (*http.Response, error) {
	var err error

	for range 5 {
		var resp *http.Response

		resp, err = client.Do(req)
		if err == nil {
			return resp, nil
		}

		time.Sleep(time.Second)
	}

	return nil, fmt.Errorf("http request timed out after five seconds: %w", err)
}
