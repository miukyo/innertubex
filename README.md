# innertubex (Go)

Pure-Go rewrite of [`MetrolistGroup/innertubex`](https://github.com/MetrolistGroup/innertubex) (and [`MetrolistGroup/quackjs`](https://github.com/MetrolistGroup/quackjs)) with **zero external dependencies** and **`CGO_ENABLED=0`**.

## Requirements

- Go 1.24 or later (standard library only; no `cgo`, no `gcc`, no Node.js)

```sh
go get github.com/miukyo/innertubex
```

## Package Map (5-Layer Acyclic DAG)

| Layer | Package | Responsibility |
| --- | --- | --- |
| 0 | [`utils/`](./utils) | Cookie/visitor sanitization, strict RFC 3986 query encoding, URL parsing, SHA-1 helper |
| 0 | [`internal/httpx/`](./internal/httpx) | Bounded response reading with early-stop streaming, gzip wrapper, no-redirect client cloning |
| 0 | [`quackjs/`](./quackjs) | Pure-Go engine executing YouTube player JS signature deciphering and `n`-parameter transforms |
| 1 | [`models/`](./models), [`models/body/`](./models/body), [`models/response/`](./models/response), [`internal/formatselect/`](./internal/formatselect) | Context/locale types, all 38 `YouTubeClient` presets, request/response DTOs, bounded slice decoders, audio/video format selectors |
| 2 | root (`package innertubex`) | Thread-safe `InnerTube` client, immutable `SessionSnapshot` binding, SAPISID auth, coalesced visitor fetch, captions, mutations |
| 3 | [`pages/`](./pages) | Order-preserving JSON AST parser, InnerTube page/search/album/artist/playlist/lyrics parsers, `iter.Seq2` pagination (`ContinuationSeq`) |
| 3 | [`cipher/`](./cipher) | Player script cache/fetcher, remote STS config store, `quackjs`-backed `Service` for signature deciphering & `n`-transforms |
| 3 | [`extraction/potoken/`](./extraction/potoken) | BotGuard attestation challenge extraction, trusted interpreter URL allowlist, integrity token & Uint8Array helpers |
| 3 | [`sabr/`](./sabr) | Wire-level protobuf codec, prefix-coded UMP stream reader, `AudioStream`/`VideoStream` with `iter.Seq2` & `io.ReadCloser`, late PO token supplier |
| 4 | [`extraction/`](./extraction) | All 38 client manifests (37 benchmark options), `ContentAwareFallbackStrategy`, `InMemoryClientHealthMonitor`, DRM-rejecting `json_scanner`, `YtConfigParserImpl`, `playerClientDirector`, `InnerTubeExtractor` |
| 5 | [`cmd/harness/`](./cmd/harness) | Offline-capable playback/benchmark CLI with allowlist capture, HLS session reader, loopback byte-range bridge, Linux FD 3/4 Chromium PO token runtime |

## Usage Examples

### Basic InnerTube client

```go
package main

import (
	"context"
	"fmt"
	"net/http"

	"github.com/miukyo/innertubex"
	"github.com/miukyo/innertubex/pages"
)

func main() {
	ctx := context.Background()
	it := innertubex.New(&http.Client{})
	defer it.Close()

	page, err := pages.GetSearchPage(ctx, it, "never gonna give you up", pages.SearchFilterSongs)
	if err != nil {
		panic(err)
	}
	fmt.Printf("items=%d continuation=%v\n", len(page.Items()), page.Continuation)
}
```

### Cipher / `quackjs`

```go
prog, err := quackjs.Compile(playerJS, nil)
if err != nil {
	return err
}
sig, err := prog.DecipherSignature(rawSig)
nVal, err := prog.TransformN(rawN)
```

### Stream extraction & SABR

```go
store := cipher.NewRemotePlayerConfigStore(hc, nil)
cipherSvc := cipher.NewService(hc, store)
defer cipherSvc.Dispose()

ext := extraction.NewInnerTubeExtractor(
	extraction.NewYtConfigParser(hc, it, store, cipherSvc, nil),
	cipherSvc,
	it,
)
stream, err := ext.Extract(ctx, "dQw4w9WgXcQ", extraction.DefaultContentHints(), nil, extraction.AudioQualityHigh, "")
if err != nil {
	return err
}
if stream.SabrBootstrap != nil {
	audio := sabr.NewAudioStream(hc, *stream.SabrBootstrap)
	for chunk, err := range audio.Chunks(ctx) {
		if err != nil {
			return err
		}
		_ = chunk.Data
	}
}
```

### Runnable Examples

| Example | Command |
| --- | --- |
| Search & paginate | `go run ./examples/search -query "never gonna give you up" -filter songs -pages 1` |
| Browse pages, queues & lyrics | `go run ./examples/browse -mode home` (or `-mode lyrics -id dQw4w9WgXcQ`, `-mode album -id MPREb_...`, `-mode queue -id dQw4w9WgXcQ`) |
| Extract audio/video stream (optionally save) | `go run ./examples/extract -id dQw4w9WgXcQ -quality HIGH` (add `-out audio.bin` or `-video -max-height 720`) |
| Timed transcripts (standard YouTube / Music) | `go run ./examples/transcript -id dQw4w9WgXcQ -client web -limit 30` |
| Compile & run `quackjs` player decipher/n-transform | `go run ./examples/quackjs -player-js /path/to/base.js.gz` (omit `-player-js` to fetch live) |

### Playback harness CLI

```sh
CGO_ENABLED=0 go run ./cmd/harness --help
CGO_ENABLED=0 go run ./cmd/harness --list-clients
```

## Security & Redaction Guarantees

- `String()` methods redact credentials, cookies, tokens, URLs, and sensitive IDs on `SessionSnapshot`, `TranscriptCue`, `PageContinuation`, `PoTokenResult`, `TVBearerCredential`, `PlayerConfig`, `PlaybackTrackingData`, `ExtractedMediaMetadata`, `ExtractedStream`, `ContentHints`, `WebPageAttestationContext`, `IntegrityTokenData`, `sabr.Bootstrap`, `sabr.Context`, `sabr.NextRequestPolicyEvent`, and `sabr.RedirectEvent`.
- Authenticated, stats, config, cipher, media, and SABR requests disable automatic redirects and validate HTTPS:443 host/path allowlists, no userinfo, and no percent-decoded `.`/`..` dot-segments.
- Response bodies, JSON nesting/entry counts, and protocol allocations are strictly bounded prior to decoding.
- `extraction` rejects DRM-flagged player responses; `cmd/harness` rejects DRM HLS encryption methods (`METHOD` other than `NONE`/`AES-128`) and encrypted init segments.
- On Linux, `cmd/harness` launches Chromium inside `unshare -Un --map-current-user` and communicates directly over `exec.Cmd.ExtraFiles` FDs 3/4 with no Node.js bridge or listening CDP port.

## Verification

```sh
go list -m all
CGO_ENABLED=0 go vet ./...
CGO_ENABLED=0 go test -count=1 ./...
CGO_ENABLED=0 go run ./cmd/harness --list-clients
```

To run real-player `quackjs` parity checks (186 goldens across 6 players), set `QUACKJS_FIXTURES_DIR` to the upstream `quackjs/fixtures` directory:

```sh
CGO_ENABLED=0 QUACKJS_FIXTURES_DIR=/path/to/quackjs/fixtures go test -v -count=1 -run TestPlayerParity ./quackjs
```

## License & Attribution

Licensed under the **GNU General Public License v3.0** — see [LICENSE](./LICENSE).

Rewritten in Go from:
- [`MetrolistGroup/innertubex`](https://github.com/MetrolistGroup/innertubex) (`e1909869d447f6bc8b570f61c03070e61ea974bc`)
- [`MetrolistGroup/quackjs`](https://github.com/MetrolistGroup/quackjs) (`d867d98f9f2562009399cdfecd67e626a086f878`)
