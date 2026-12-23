package quackjs

import (
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

type fixtureManifest struct {
	SchemaVersion int             `json:"schemaVersion"`
	Players       []fixturePlayer `json:"players"`
}

type fixturePlayer struct {
	ID                  string `json:"id"`
	File                string `json:"file"`
	SHA256              string `json:"sha256"`
	Bytes               int    `json:"bytes"`
	SignatureExpression string `json:"signatureExpression"`
	NClass              string `json:"nClass"`
	SignatureTimestamp  int    `json:"signatureTimestamp"`
}

type goldenFile struct {
	SchemaVersion int            `json:"schemaVersion"`
	Players       []goldenPlayer `json:"players"`
}

type goldenPlayer struct {
	ID        string       `json:"id"`
	SHA256    string       `json:"sha256"`
	Signature []goldenCase `json:"signature"`
	N         []goldenCase `json:"n"`
}

type goldenCase struct {
	Name   string `json:"name"`
	Input  string `json:"input"`
	Output string `json:"output"`
}

func loadFixtureSource(t *testing.T, dir string, p fixturePlayer) string {
	t.Helper()
	path := filepath.Join(dir, p.File)
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer f.Close()

	var r io.Reader = f
	if strings.HasSuffix(p.File, ".gz") {
		gr, err := gzip.NewReader(f)
		if err != nil {
			t.Fatalf("gzip %s: %v", path, err)
		}
		defer gr.Close()
		r = gr
	}
	raw, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	if len(raw) != p.Bytes {
		t.Fatalf("%s: size=%d want %d", p.ID, len(raw), p.Bytes)
	}
	sum := sha256.Sum256(raw)
	if got := hex.EncodeToString(sum[:]); got != p.SHA256 {
		t.Fatalf("%s: sha256=%s want %s", p.ID, got, p.SHA256)
	}
	return string(raw)
}

func TestPlayerParity(t *testing.T) {
	dir := os.Getenv("QUACKJS_FIXTURES_DIR")
	if dir == "" {
		t.Skip("QUACKJS_FIXTURES_DIR not set; skipping real-player parity suite")
	}

	manifestBytes, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	var manifest fixtureManifest
	if err := json.Unmarshal(manifestBytes, &manifest); err != nil {
		t.Fatalf("decode manifest: %v", err)
	}

	goldensBytes, err := os.ReadFile(filepath.Join(dir, "goldens.json"))
	if err != nil {
		t.Fatalf("read goldens: %v", err)
	}
	var goldens goldenFile
	if err := json.Unmarshal(goldensBytes, &goldens); err != nil {
		t.Fatalf("decode goldens: %v", err)
	}

	byID := make(map[string]goldenPlayer, len(goldens.Players))
	for _, gp := range goldens.Players {
		byID[gp.ID] = gp
	}

	totalCases := 0
	for _, p := range manifest.Players {
		gp, ok := byID[p.ID]
		if !ok {
			t.Fatalf("missing goldens for player %s", p.ID)
		}
		if gp.SHA256 != p.SHA256 {
			t.Fatalf("sha mismatch between manifest and goldens for %s", p.ID)
		}
		src := loadFixtureSource(t, dir, p)
		totalCases += len(gp.Signature) + len(gp.N)

		for _, mode := range []string{"hinted", "hint-free"} {
			t.Run(p.ID+"/"+mode, func(t *testing.T) {
				var hints *PlayerHints
				if mode == "hinted" {
					hints = &PlayerHints{
						SignatureExpression: p.SignatureExpression,
						NClass:              p.NClass,
						SignatureTimestamp:  p.SignatureTimestamp,
					}
				}
				prog, err := Compile(src, hints)
				if err != nil {
					t.Fatalf("Compile(%s, %s) failed: %v", p.ID, mode, err)
				}
				if prog.SignatureTimestamp() == nil || *prog.SignatureTimestamp() != p.SignatureTimestamp {
					t.Fatalf("sts=%v want %d", prog.SignatureTimestamp(), p.SignatureTimestamp)
				}

				// Run forward, reverse, forward to detect state leakage and cold/warm linear plan bugs.
				for pass := 0; pass < 3; pass++ {
					reverse := pass == 1
					for i := 0; i < len(gp.Signature); i++ {
						idx := i
						if reverse {
							idx = len(gp.Signature) - 1 - i
						}
						tc := gp.Signature[idx]
						got, err := prog.DecipherSignature(tc.Input)
						if err != nil {
							t.Fatalf("pass=%d sig[%s] err: %v", pass, tc.Name, err)
						}
						if got != tc.Output {
							t.Fatalf("pass=%d sig[%s] got=%q want=%q", pass, tc.Name, got, tc.Output)
						}
					}
					for i := 0; i < len(gp.N); i++ {
						idx := i
						if reverse {
							idx = len(gp.N) - 1 - i
						}
						tc := gp.N[idx]
						got, err := prog.TransformN(tc.Input)
						if err != nil {
							t.Fatalf("pass=%d n[%s] err: %v", pass, tc.Name, err)
						}
						if got != tc.Output {
							t.Fatalf("pass=%d n[%s] got=%q want=%q", pass, tc.Name, got, tc.Output)
						}
						if pass == 0 {
							interpU16, err := prog.transformNInterpretedU16(u16FromUTF8(tc.Input))
							if err != nil {
								t.Fatalf("interp n[%s] err: %v", tc.Name, err)
							}
							if u16ToUTF8(interpU16) != tc.Output {
								t.Fatalf("interp n[%s] got=%q want=%q", tc.Name, u16ToUTF8(interpU16), tc.Output)
							}
						}
					}
				}

				// Concurrent stress test across goroutines sharing one PlayerProgram.
				var wg sync.WaitGroup
				errCh := make(chan error, 16)
				for g := 0; g < 4; g++ {
					wg.Add(1)
					go func() {
						defer wg.Done()
						for _, tc := range gp.Signature[:3] {
							got, err := prog.DecipherSignature(tc.Input)
							if err != nil {
								errCh <- err
								return
							}
							if got != tc.Output {
								errCh <- &UnsupportedPlayerError{Message: "concurrent sig mismatch: " + tc.Name}
								return
							}
						}
						for _, tc := range gp.N[:3] {
							got, err := prog.TransformN(tc.Input)
							if err != nil {
								errCh <- err
								return
							}
							if got != tc.Output {
								errCh <- &UnsupportedPlayerError{Message: "concurrent n mismatch: " + tc.Name}
								return
							}
						}
					}()
				}
				wg.Wait()
				close(errCh)
				for err := range errCh {
					t.Fatalf("concurrency error: %v", err)
				}
			})
		}
	}
	t.Logf("verified %d players, %d total golden cases (hinted AND hint-free)", len(manifest.Players), totalCases)
}
