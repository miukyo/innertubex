package extraction

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/miukyo/innertubex/models"
	"github.com/miukyo/innertubex/sabr"
)

func TestRedactedStringRepresentations(t *testing.T) {
	sts := 20123
	cfg := PlayerConfig{
		PlayerURL:          "https://www.youtube.com/s/player/abcd1234/base.js",
		SignatureTimestamp: &sts,
		VisitorData:        "SECRET_VISITOR",
		ClientVersion:      "1.20250101",
		EncryptedHostFlags: "SECRET_FLAGS",
	}
	for _, secret := range []string{"abcd1234", "SECRET_VISITOR", "1.20250101", "SECRET_FLAGS"} {
		if strings.Contains(cfg.String(), secret) {
			t.Fatalf("PlayerConfig.String leaked %q: %s", secret, cfg.String())
		}
	}

	po := PoTokenResult{
		PlayerRequestToken: "SECRET_PLAYER_PO",
		StreamingDataToken: "SECRET_GVS_PO",
		VisitorData:        "SECRET_VISITOR",
	}
	for _, secret := range []string{"SECRET_PLAYER_PO", "SECRET_GVS_PO", "SECRET_VISITOR"} {
		if strings.Contains(po.String(), secret) {
			t.Fatalf("PoTokenResult.String leaked %q: %s", secret, po.String())
		}
	}

	cred, err := NewTVBearerCredential("SECRET_BEARER_TOKEN", "TVHTML5", time.Now().Add(time.Minute), 1, "SECRET_VISITOR")
	if err != nil {
		t.Fatalf("NewTVBearerCredential failed: %v", err)
	}
	for _, secret := range []string{"SECRET_BEARER_TOKEN", "SECRET_VISITOR"} {
		if strings.Contains(cred.String(), secret) {
			t.Fatalf("TVBearerCredential.String leaked %q: %s", secret, cred.String())
		}
	}

	pt := PlaybackTrackingData{
		ClientPlaybackNonce: "SECRET_CPN_12345",
		PlaybackURL:         "https://s.youtube.com/api/stats/playback?secret=1",
		WatchtimeURL:        "https://s.youtube.com/api/stats/watchtime?secret=2",
	}
	for _, secret := range []string{"SECRET_CPN_12345", "secret=1", "secret=2"} {
		if strings.Contains(pt.String(), secret) {
			t.Fatalf("PlaybackTrackingData.String leaked %q: %s", secret, pt.String())
		}
	}

	meta := ExtractedMediaMetadata{
		Title:     "SECRET_TITLE",
		Author:    "SECRET_AUTHOR",
		ChannelID: "SECRET_CHANNEL",
		ViewCount: "999999",
	}
	for _, secret := range []string{"SECRET_TITLE", "SECRET_AUTHOR", "SECRET_CHANNEL", "999999"} {
		if strings.Contains(meta.String(), secret) {
			t.Fatalf("ExtractedMediaMetadata.String leaked %q: %s", secret, meta.String())
		}
	}

	stream := ExtractedStream{
		VideoID:            "dQw4w9WgXcQ",
		AudioURL:           "https://rr1.googlevideo.com/videoplayback?sig=SECRET_SIG",
		Headers:            map[string]string{"Cookie": "SAPISID=SECRET_COOKIE"},
		VideoURL:           "https://rr1.googlevideo.com/videoplayback?sig=SECRET_VSIG",
		MediaMetadata:      &meta,
		SabrBootstrap:      &sabr.Bootstrap{ServerAbrStreamingURL: "https://rr1.googlevideo.com/videoplayback?sig=SABR"},
		SabrVideoBootstrap: &sabr.Bootstrap{},
	}
	for _, secret := range []string{"dQw4w9WgXcQ", "SECRET_SIG", "SECRET_COOKIE", "SECRET_VSIG", "SABR"} {
		if strings.Contains(stream.String(), secret) {
			t.Fatalf("ExtractedStream.String leaked %q: %s", secret, stream.String())
		}
	}

	hints := ContentHints{EndpointParams: "SECRET_ENDPOINT_PARAMS"}
	if strings.Contains(hints.String(), "SECRET_ENDPOINT_PARAMS") {
		t.Fatalf("ContentHints.String leaked EndpointParams: %s", hints.String())
	}
	if !strings.Contains(hints.String(), "endpointParamsPresent=true") {
		t.Fatalf("expected endpointParamsPresent=true in %s", hints.String())
	}

	tKey := terminalCacheKey{videoID: "SECRET_VID", excludedKey: "WEB_REMIX"}
	if strings.Contains(tKey.String(), "SECRET_VID") {
		t.Fatalf("terminalCacheKey.String leaked videoID: %s", tKey.String())
	}
	pKey := playerRequestKey{client: models.ClientWebRemix, videoID: "SECRET_VID", poToken: "SECRET_PO"}
	if strings.Contains(pKey.String(), "SECRET_VID") || strings.Contains(pKey.String(), "SECRET_PO") {
		t.Fatalf("playerRequestKey.String leaked secrets: %s", pKey.String())
	}
	poKey := poTokenRequestKey{videoID: "SECRET_VID", visitorData: "SECRET_VD", cookie: "SECRET_CK"}
	if strings.Contains(poKey.String(), "SECRET_VID") || strings.Contains(poKey.String(), "SECRET_VD") || strings.Contains(poKey.String(), "SECRET_CK") {
		t.Fatalf("poTokenRequestKey.String leaked secrets: %s", poKey.String())
	}
}

func TestCatalogCountsAndValidation(t *testing.T) {
	if got := len(AllManifests); got != 38 {
		t.Fatalf("expected 38 manifests in AllManifests, got %d", got)
	}
	if got := len(BenchmarkOptions()); got != 37 {
		t.Fatalf("expected 37 benchmark options, got %d", got)
	}
	if FindBenchmarkOption("WEB") != nil {
		t.Fatalf("API-only WEB manifest must not appear in BenchmarkOptions")
	}
	if FindManifestByID("WEB") == nil {
		t.Fatalf("WEB manifest must exist in AllManifests")
	}
	if _, err := NewTVBearerCredential("bad token with space", "TVHTML5", time.Now().Add(time.Minute), 1, ""); err == nil {
		t.Fatalf("expected whitespace bearer token to be rejected")
	}
	if _, err := NewTVBearerCredential("ok", "UNKNOWN_PROFILE", time.Now().Add(time.Minute), 1, ""); err == nil {
		t.Fatalf("expected unapproved TV profile to be rejected")
	}
	if _, err := NewTVBearerCredential("ok", "TVHTML5", time.Now().Add(time.Minute), -1, ""); err == nil {
		t.Fatalf("expected negative generation to be rejected")
	}
	if _, err := NewTVBearerCredential("ok", "TVHTML5", time.Now().Add(time.Minute), 0, "bad\r\nvisitor"); err == nil {
		t.Fatalf("expected CRLF visitorData to be rejected")
	}
}

func TestPlaybackNonceAndURLAllowlists(t *testing.T) {
	cpn := GenerateClientPlaybackNonce()
	if !validNonce(cpn) {
		t.Fatalf("generated invalid CPN: %q", cpn)
	}
	raw := "https://rr1---sn.googlevideo.com/videoplayback?itag=251&expire=1900000000#frag"
	appended := AppendClientPlaybackNonce(raw, cpn)
	if !strings.Contains(appended, "&cpn="+cpn+"#frag") {
		t.Fatalf("unexpected appended CPN URL: %s", appended)
	}
	cpn2 := GenerateClientPlaybackNonce()
	replaced := ReplaceClientPlaybackNonce(appended, cpn2)
	if !strings.Contains(replaced, "&cpn="+cpn2+"#frag") || strings.Contains(replaced, cpn) {
		t.Fatalf("unexpected replaced CPN URL: %s", replaced)
	}
	// Disallowed host must remain untouched.
	evil := "https://evil.example/videoplayback?itag=251"
	if got := AppendClientPlaybackNonce(evil, cpn); got != evil {
		t.Fatalf("must not append CPN to untrusted URL: %s", got)
	}
	if isAllowedMediaURL("https://rr1.googlevideo.com:8443/videoplayback?itag=251") {
		t.Fatalf("must reject non-443 media URL")
	}
	if isAllowedMediaURL("https://user:pass@rr1.googlevideo.com/videoplayback?itag=251") {
		t.Fatalf("must reject userinfo media URL")
	}
	if !isAllowedHlsURL("https://manifest.googlevideo.com/api/manifest/hls_variant/foo/index.m3u8") {
		t.Fatalf("expected valid googlevideo HLS URL to be allowed")
	}
	if isAllowedHlsURL("https://manifest.googlevideo.com/videoplayback") {
		t.Fatalf("must reject non-manifest path for HLS")
	}
}

func TestSabrTokenSupplier(t *testing.T) {
	if SabrTokenSupplier(nil, "dQw4w9WgXcQ", "vd", "") != nil {
		t.Fatalf("nil TokenProvider should return nil supplier")
	}
	if SabrTokenSupplier(unavailableTokenProvider{}, "dQw4w9WgXcQ", "", "") != nil {
		t.Fatalf("empty visitorData should return nil supplier")
	}
	tp := &fakeTokenProvider{
		result: &PoTokenResult{PlayerRequestToken: "p", StreamingDataToken: "gvs_tok", VisitorData: "vd"},
	}
	sup := SabrTokenSupplier(tp, "dQw4w9WgXcQ", "vd", "c=1")
	got, err := sup(context.Background())
	if err != nil || string(got) != "gvs_tok" {
		t.Fatalf("expected gvs_tok, got %q err=%v", string(got), err)
	}
}
