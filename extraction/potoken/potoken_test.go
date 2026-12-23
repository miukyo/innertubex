package potoken

import (
	"strings"
	"testing"
)

func TestWebPageAttestationExtractionAndRedaction(t *testing.T) {
	page := `<script>ytcfg.set({"EVENT_ID":"ev-secret-123"});</script>
<script>window.ytAtN('k', {"R":"{\"bgChallenge\":{\"interpreterUrl\":{\"privateDoNotAccessOrElseTrustedResourceUrlWrappedValue\":\"//www.google.com/js/th/0123456789abcdefghij.js\"},\"interpreterHash\":\"h1\",\"program\":\"prog\",\"globalName\":\"gn\"}}"});</script>`
	ctx, err := ParseWebPageAttestationContext(page)
	if err != nil {
		t.Fatalf("ParseWebPageAttestationContext: %v", err)
	}
	if ctx.EventID != "ev-secret-123" || !strings.Contains(ctx.Challenge, "bgChallenge") {
		t.Fatalf("unexpected context: %+v", ctx)
	}
	if strings.Contains(ctx.String(), "ev-secret-123") || strings.Contains(ctx.String(), "prog") {
		t.Fatalf("WebPageAttestationContext.String() leaked data: %q", ctx.String())
	}

	// ytAtR fallback
	rPage := `<script>ytcfg.set({"EVENT_ID":"ev2"});window.ytAtR = "{\"bgChallenge\":{\"interpreterUrl\":{\"privateDoNotAccessOrElseTrustedResourceUrlWrappedValue\":\"https://www.gstatic.com/botguard.js\"},\"interpreterHash\":\"h\",\"program\":\"p\",\"globalName\":\"g\"}}";</script>`
	rCtx, err := ParseWebPageAttestationContext(rPage)
	if err != nil || rCtx.EventID != "ev2" {
		t.Fatalf("ytAtR failed: %+v err=%v", rCtx, err)
	}

	// Untrusted interpreter URLs rejected
	for _, bad := range []string{
		"http://www.gstatic.com/botguard.js",
		"https://evil.example/botguard.js",
		"https://www.google.com/js/th/short.js",
		"https://www.google.com/js/th/%2e%2e/botguard.js",
	} {
		if _, err := RequireTrustedAttestationInterpreterURL(bad); err == nil {
			t.Fatalf("expected rejection for %q", bad)
		}
	}

	// Integrity & U8 helpers
	tok, err := ParseIntegrityTokenData(`["AQID", 3600]`)
	if err != nil || tok.LifetimeSeconds != 3600 || tok.TokenJavaScript != "new Uint8Array([1,2,3])" {
		t.Fatalf("ParseIntegrityTokenData: %v err=%v", tok, err)
	}
	if strings.Contains(tok.String(), "1,2,3") {
		t.Fatalf("IntegrityTokenData.String() leaked token: %q", tok.String())
	}
	b64, err := U8ToBase64("1,2,3")
	if err != nil || b64 != "AQID" {
		t.Fatalf("U8ToBase64: %q err=%v", b64, err)
	}
	u8, err := StringToU8("abc")
	if err != nil || u8 != "new Uint8Array([97,98,99])" {
		t.Fatalf("StringToU8: %q err=%v", u8, err)
	}
	data, err := ParseAttestationChallengeData(rCtx.Challenge, "/*js*/")
	if err != nil || !strings.Contains(data, "interpreterJavascript") {
		t.Fatalf("ParseAttestationChallengeData: %q err=%v", data, err)
	}
}
