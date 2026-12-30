package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestInstallGeofilesFallsBackToBranchOnPerAttemptTimeout(t *testing.T) {
	previousMeta, previousIdle := geofileMetadataTimeout, geofileReadIdleTimeout
	geofileMetadataTimeout, geofileReadIdleTimeout = 200*time.Millisecond, 200*time.Millisecond
	t.Cleanup(func() { geofileMetadataTimeout, geofileReadIdleTimeout = previousMeta, previousIdle })
	for _, stallMetadata := range []bool{true, false} {
		t.Run(fmt.Sprintf("metadata=%t", stallMetadata), func(t *testing.T) {
			const payload = "verified branch data"
			var hits atomic.Int32
			mux := http.NewServeMux()
			mux.HandleFunc("/a/releases/latest/download/geoip.dat", func(w http.ResponseWriter, r *http.Request) {
				if stallMetadata {
					<-r.Context().Done()
					return
				}
				http.Redirect(w, r, "/a/releases/download/v1/geoip.dat", http.StatusFound)
			})
			mux.HandleFunc("/a/releases/download/v1/geoip.dat", func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusOK)
				w.(http.Flusher).Flush()
				<-r.Context().Done()
			})
			mux.HandleFunc("/a/release/geoip.dat", func(w http.ResponseWriter, _ *http.Request) {
				hits.Add(1)
				_, _ = w.Write([]byte(payload))
			})
			mux.HandleFunc("/a/release/geoip.dat.sha256sum", func(w http.ResponseWriter, _ *http.Request) {
				_, _ = fmt.Fprintf(w, "%x  geoip.dat\n", sha256.Sum256([]byte(payload)))
			})
			srv := httptest.NewServer(mux)
			t.Cleanup(srv.Close)
			bin := geofileTestEnv(t, map[string]geofileEntry{"geoip.dat": {srv.URL + "/a", "geoip.dat", "geoip.dat"}})
			var restarted bool
			restartStub(t, &restarted)
			if err := (&ServerService{}).UpdateGeofile("geoip.dat"); err != nil {
				t.Fatalf("healthy parent did not fall back after attempt timeout: %v", err)
			}
			if got, err := os.ReadFile(filepath.Join(bin, "geoip.dat")); err != nil || string(got) != payload || hits.Load() != 1 {
				t.Fatalf("branch payload = %q, err=%v hits=%d", got, err, hits.Load())
			}
		})
	}
}

func TestInstallGeofilesSkipsBranchFallbackWhenParentCanceled(t *testing.T) {
	started := make(chan struct{})
	var branchHits atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/a/releases/latest/download/geoip.dat", func(_ http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
	})
	mux.HandleFunc("/a/release/geoip.dat", func(w http.ResponseWriter, _ *http.Request) {
		branchHits.Add(1)
		http.Error(w, "unexpected fallback", http.StatusInternalServerError)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := (&ServerService{}).stageGeofileRelease(ctx, srv.Client(), []geofileEntry{{srv.URL + "/a", "geoip.dat", "geoip.dat"}}, dir, dir)
		done <- err
	}()
	awaitGeofileBarrier(t, started, "release metadata request")
	cancel()
	if err := awaitGeofileResult(t, done); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled parent error = %v", err)
	}
	if branchHits.Load() != 0 {
		t.Fatalf("canceled parent started %d fallback requests", branchHits.Load())
	}
	if _, err := os.Stat(filepath.Join(dir, "geoip.dat")); !os.IsNotExist(err) {
		t.Fatalf("canceled download staged a file: %v", err)
	}
}

func awaitGeofileBarrier(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

func awaitGeofileResult(t *testing.T, ch <-chan error) error {
	t.Helper()
	select {
	case err := <-ch:
		return err
	case <-time.After(5 * time.Second):
		t.Fatal("canceled request did not return")
		return nil
	}
}

func TestMasterRoutingCanceledAfterLockDoesNotMutate(t *testing.T) {
	initRoutingDB(t)
	coreAccepts(t)
	master := &MasterRoutingService{}
	existing := []byte(`[{"domain":["a.example"],"outboundTag":"direct"}]`)
	hash, err := master.AcceptContext(t.Context(), masterA, existing)
	if err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{`[]`, `[{"domain":["b.example"],"outboundTag":"direct"}]`} {
		ctx, cancel := context.WithCancel(t.Context())
		masterRoutingMu.Lock()
		entered := make(chan struct{})
		done := make(chan error, 1)
		go func() {
			close(entered)
			_, err := master.AcceptContext(ctx, masterA, []byte(raw))
			done <- err
		}()
		<-entered
		cancel()
		masterRoutingMu.Unlock()
		if err := awaitGeofileResult(t, done); !errors.Is(err, context.Canceled) {
			t.Errorf("canceled AcceptContext returned %v", err)
		}
		rows, err := master.List()
		if err != nil || len(rows) != 1 || rows[0].Hash != hash {
			t.Fatalf("canceled request changed stored policy: %v (%v)", rows, err)
		}
	}
}

func TestStageGeofileSlowSteadyStreamExceedingSingleIdleWindowSucceeds(t *testing.T) {
	prevIdle := geofileReadIdleTimeout
	geofileReadIdleTimeout = 150 * time.Millisecond
	t.Cleanup(func() { geofileReadIdleTimeout = prevIdle })

	const (
		chunks   = 10
		interval = 40 * time.Millisecond
	)
	chunk := strings.Repeat("G", 64)
	payload := strings.Repeat(chunk, chunks)
	sum := sha256.Sum256([]byte(payload))
	sumLine := fmt.Sprintf("%s  geoip.dat\n", hex.EncodeToString(sum[:]))

	mux := http.NewServeMux()
	mux.HandleFunc("/slow/releases/latest/download/geoip.dat", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/slow/releases/download/v1/geoip.dat", http.StatusFound)
	})
	mux.HandleFunc("/slow/releases/download/v1/geoip.dat", func(w http.ResponseWriter, r *http.Request) {
		flusher, _ := w.(http.Flusher)
		for range chunks {
			if _, err := w.Write([]byte(chunk)); err != nil {
				return
			}
			if flusher != nil {
				flusher.Flush()
			}
			select {
			case <-time.After(interval):
			case <-r.Context().Done():
				return
			}
		}
	})
	mux.HandleFunc("/slow/releases/download/v1/geoip.dat.sha256sum", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(sumLine))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	binFolder := geofileTestEnv(t, map[string]geofileEntry{
		"geoip.dat": {srv.URL + "/slow", "geoip.dat", "geoip.dat"},
	})
	var restarted bool
	restartStub(t, &restarted)

	start := time.Now()
	if err := (&ServerService{}).UpdateGeofile("geoip.dat"); err != nil {
		t.Fatalf("slow-but-steady UpdateGeofile failed after %v: %v", time.Since(start), err)
	}
	if elapsed := time.Since(start); elapsed <= geofileReadIdleTimeout {
		t.Fatalf("download finished in %v, expected longer than single idle window %v", elapsed, geofileReadIdleTimeout)
	}
	got, err := os.ReadFile(filepath.Join(binFolder, "geoip.dat"))
	if err != nil || string(got) != payload {
		t.Fatalf("installed geofile len=%d err=%v, want len=%d", len(got), err, len(payload))
	}
	if !restarted {
		t.Fatal("expected xray restart after installing geofile")
	}
}

func TestStageGeofileRejectsOversizedBody(t *testing.T) {
	prevLimit := maxGeofileBytes
	maxGeofileBytes = 1024
	t.Cleanup(func() { maxGeofileBytes = prevLimit })

	for _, tc := range []struct {
		name    string
		size    int
		chunked bool
		wantErr bool
	}{
		{name: "exact limit succeeds", size: 1024, wantErr: false},
		{name: "over limit with content-length rejected", size: 1025, wantErr: true},
		{name: "over limit chunked stream rejected", size: 2048, chunked: true, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payload := strings.Repeat("A", tc.size)
			sum := sha256.Sum256([]byte(payload))
			sumLine := fmt.Sprintf("%s  geoip.dat\n", hex.EncodeToString(sum[:]))

			mux := http.NewServeMux()
			mux.HandleFunc("/a/releases/latest/download/geoip.dat", func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, "/a/releases/download/v1/geoip.dat", http.StatusFound)
			})
			mux.HandleFunc("/a/releases/download/v1/geoip.dat", func(w http.ResponseWriter, r *http.Request) {
				if tc.chunked {
					flusher, _ := w.(http.Flusher)
					for off := 0; off < len(payload); off += 256 {
						end := min(off+256, len(payload))
						_, _ = w.Write([]byte(payload[off:end]))
						if flusher != nil {
							flusher.Flush()
						}
					}
					return
				}
				_, _ = w.Write([]byte(payload))
			})
			mux.HandleFunc("/a/releases/download/v1/geoip.dat.sha256sum", func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(sumLine))
			})
			srv := httptest.NewServer(mux)
			t.Cleanup(srv.Close)

			binFolder := geofileTestEnv(t, map[string]geofileEntry{
				"geoip.dat": {srv.URL + "/a", "geoip.dat", "geoip.dat"},
			})
			var restarted bool
			restartStub(t, &restarted)

			err := (&ServerService{}).UpdateGeofile("geoip.dat")
			if tc.wantErr {
				if err == nil || !strings.Contains(err.Error(), "exceeds maximum allowed size") {
					t.Fatalf("UpdateGeofile error = %v, want oversized-file rejection", err)
				}
				if _, statErr := os.Stat(filepath.Join(binFolder, "geoip.dat")); !os.IsNotExist(statErr) {
					t.Fatalf("oversized geofile must not be installed (stat: %v)", statErr)
				}
				if restarted {
					t.Fatal("xray must not restart when oversized download is rejected")
				}
				return
			}
			if err != nil {
				t.Fatalf("UpdateGeofile at exact limit failed: %v", err)
			}
			got, readErr := os.ReadFile(filepath.Join(binFolder, "geoip.dat"))
			if readErr != nil || len(got) != tc.size {
				t.Fatalf("installed geofile len = %d (err %v), want %d", len(got), readErr, tc.size)
			}
		})
	}
}

func TestHardenedMasterRoutingAcceptRejectsInvalidMasterGuid(t *testing.T) {
	initRoutingDB(t)
	coreAccepts(t)
	svc := &MasterRoutingService{}
	policy := []byte(`[{"domain":["a.example"],"outboundTag":"blocked"}]`)

	invalid := []struct {
		name    string
		guid    string
		wantErr string
	}{
		{name: "empty", guid: "", wantErr: "masterGuid is required"},
		{name: "spaces only", guid: "   ", wantErr: "masterGuid is required"},
		{name: "too long", guid: strings.Repeat("a", maxPanelGuidLen+1), wantErr: "masterGuid is too long"},
		{name: "newline control char", guid: "master\ninject", wantErr: "invalid characters"},
		{name: "carriage return", guid: "master\rinject", wantErr: "invalid characters"},
		{name: "nul byte", guid: "master\x00id", wantErr: "invalid characters"},
		{name: "tab char", guid: "master\tid", wantErr: "invalid characters"},
		{name: "inner space", guid: "master one", wantErr: "invalid characters"},
		{name: "slash", guid: "../master", wantErr: "invalid characters"},
	}

	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := svc.AcceptContext(t.Context(), tc.guid, policy); err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("Accept(%q) = %v, want error containing %q", tc.guid, err, tc.wantErr)
			}
		})
	}

	rows, err := svc.List()
	if err != nil || len(rows) != 0 {
		t.Fatalf("invalid masterGuids stored rows: %+v (%v)", rows, err)
	}
}

func TestHardenedMasterRoutingAcceptEnforcesRowCapAndAllowsUpdatesAndDeletes(t *testing.T) {
	initRoutingDB(t)
	coreAccepts(t)
	svc := &MasterRoutingService{}
	policy := []byte(`[{"domain":["a.example"],"outboundTag":"blocked"}]`)

	for i := range maxMasterRoutingEntries {
		guid := fmt.Sprintf("master-%02d", i)
		if _, err := svc.AcceptContext(t.Context(), guid, policy); err != nil {
			t.Fatalf("Accept(%q) failed before cap: %v", guid, err)
		}
	}

	if _, err := svc.AcceptContext(t.Context(), "master-overflow", policy); err == nil || !strings.Contains(err.Error(), "master routing limit reached") {
		t.Fatalf("Accept beyond cap = %v, want limit error", err)
	}

	updated := []byte(`[{"domain":["updated.example"],"outboundTag":"direct"}]`)
	if _, err := svc.AcceptContext(t.Context(), "master-00", updated); err != nil {
		t.Fatalf("updating existing master at cap failed: %v", err)
	}

	if hash, err := svc.AcceptContext(t.Context(), "master-00", []byte(`[]`)); err != nil || hash != "" {
		t.Fatalf("clearing existing master at cap = (%q, %v), want empty hash and nil err", hash, err)
	}

	if _, err := svc.AcceptContext(t.Context(), "master-overflow", policy); err != nil {
		t.Fatalf("Accept after freeing a slot failed: %v", err)
	}
}

func TestSaveUploadedFileUsesRestrictedPermissions(t *testing.T) {
	dir := t.TempDir()
	srcPath := filepath.Join(dir, "upload.src")
	want := []byte("sensitive sqlite database bytes")
	if err := os.WriteFile(srcPath, want, 0o600); err != nil {
		t.Fatalf("write source file: %v", err)
	}
	src, err := os.Open(srcPath)
	if err != nil {
		t.Fatalf("open source file: %v", err)
	}
	defer src.Close()

	dstPath := filepath.Join(dir, "staged.db")
	if err := saveUploadedFile(src, dstPath); err != nil {
		t.Fatalf("saveUploadedFile: %v", err)
	}

	got, err := os.ReadFile(dstPath)
	if err != nil {
		t.Fatalf("read staged file: %v", err)
	}
	if string(got) != string(want) {
		t.Fatalf("staged content = %q, want %q", got, want)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(dstPath)
		if err != nil {
			t.Fatalf("stat staged file: %v", err)
		}
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Fatalf("staged file permissions = %04o, want 0600", perm)
		}
	}
}
