package innertubex

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/miukyo/innertubex/models"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func makeResponse(status int, body string, headers http.Header) *http.Response {
	h := make(http.Header)
	for k, v := range headers {
		h[k] = append([]string(nil), v...)
	}
	return &http.Response{
		StatusCode:    status,
		Status:        http.StatusText(status),
		Header:        h,
		Body:          io.NopCloser(strings.NewReader(body)),
		ContentLength: int64(len(body)),
	}
}

func TestSessionSnapshotRedaction(t *testing.T) {
	s := SessionSnapshot{
		Locale:             models.YouTubeLocale{GL: "US", HL: "en"},
		VisitorData:        "secret-visitor",
		DataSyncID:         "secret-datasync",
		DelegatedSessionID: "secret-page-id",
		AuthUser:           "2",
		Cookie:             "SAPISID=super-secret-sapisid",
		Sapisid:            "super-secret-sapisid",
		UseLoginForBrowse:  true,
		Generation:         7,
	}
	got := s.String()
	for _, secret := range []string{"secret-visitor", "secret-datasync", "secret-page-id", "super-secret-sapisid", "AuthUser=2"} {
		if strings.Contains(got, secret) {
			t.Fatalf("SessionSnapshot.String() leaked %q in %q", secret, got)
		}
	}
	for _, want := range []string{"visitorData=present", "dataSyncId=present", "delegatedSessionId=present", "authUser=present", "cookie=present", "sapisid=present", "generation=7"} {
		if !strings.Contains(got, want) {
			t.Fatalf("SessionSnapshot.String() missing %q in %q", want, got)
		}
	}
}

func TestSessionCompatibleAndBackfill(t *testing.T) {
	base := SessionSnapshot{Locale: models.YouTubeLocale{GL: "US", HL: "en"}, AuthUser: "0", Generation: 1}
	if !SessionCompatible(base, base) {
		t.Fatal("same generation should be compatible")
	}
	backfilled := base
	backfilled.VisitorData = "Cgt123"
	backfilled.Generation = 2
	if !SessionCompatible(base, backfilled) {
		t.Fatal("single-step visitorData backfill should be compatible")
	}
	twoSteps := backfilled
	twoSteps.Generation = 3
	if SessionCompatible(base, twoSteps) {
		t.Fatal("two-step jump should not be compatible")
	}
	changedAuth := backfilled
	changedAuth.Cookie = "SID=x"
	if SessionCompatible(base, changedAuth) {
		t.Fatal("auth change alongside backfill should not be compatible")
	}
	hadVisitor := base
	hadVisitor.VisitorData = "old"
	replacedVisitor := hadVisitor
	replacedVisitor.VisitorData = "new"
	replacedVisitor.Generation = 2
	if SessionCompatible(hadVisitor, replacedVisitor) {
		t.Fatal("replacing existing visitorData should not be compatible")
	}
}

func TestSessionLifecycleAndIsolation(t *testing.T) {
	it := New(&http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return makeResponse(200, `{}`, nil), nil
	})})
	defer it.Close()

	ch, unsub := it.SubscribeSession()
	defer unsub()
	<-ch

	it.SetLocale(models.YouTubeLocale{GL: "JP", HL: "ja"})
	it.SetRegionOverrideActive(true)
	if err := it.ReplaceSession("SAPISID=abc123; SID=s1", "vd1", "ds1", "user-2!", true, "page-99"); err != nil {
		t.Fatalf("ReplaceSession: %v", err)
	}
	snap := it.SessionSnapshot()
	if snap.AuthUser != "2" || snap.Sapisid != "abc123" || snap.DelegatedSessionID != "page-99" || !it.HasSapCookieAuth() {
		t.Fatalf("unexpected snapshot after ReplaceSession: authUser=%q sapisid=%q delegated=%q", snap.AuthUser, snap.Sapisid, snap.DelegatedSessionID)
	}

	select {
	case sub := <-ch:
		if sub.Generation != snap.Generation {
			t.Fatalf("subscriber got gen %d, want %d", sub.Generation, snap.Generation)
		}
	case <-time.After(time.Second):
		t.Fatal("subscriber did not receive session update")
	}

	// Isolation with and without account
	isoAcct := it.CreateIsolatedSession(true)
	isoAnon := it.CreateIsolatedSession(false)
	defer isoAcct.Close()
	defer isoAnon.Close()

	if isoAcct.Cookie() != snap.Cookie || isoAcct.DataSyncID() != "ds1" {
		t.Fatal("CreateIsolatedSession(true) did not copy account state")
	}
	if isoAnon.Cookie() != "" || isoAnon.DataSyncID() != "" || isoAnon.VisitorData() != "vd1" || !isoAnon.RegionOverrideActive() {
		t.Fatal("CreateIsolatedSession(false) leaked account or dropped locale/visitor state")
	}
	isoAnon.SetVisitorData("other")
	if it.VisitorData() != "vd1" {
		t.Fatal("isolated session mutation affected parent")
	}

	// ClearSessionIfMatches rejects stale snapshot and clears matching snapshot preserving locale/region
	stale := snap
	stale.Generation--
	if it.ClearSessionIfMatches(stale) {
		t.Fatal("ClearSessionIfMatches should reject stale snapshot")
	}
	if !it.ClearSessionIfMatches(snap) {
		t.Fatal("ClearSessionIfMatches should clear matching snapshot")
	}
	after := it.SessionSnapshot()
	if after.Cookie != "" || after.VisitorData != "" || after.AuthUser != "0" || after.Locale.GL != "JP" || !after.RegionOverrideActive {
		t.Fatalf("unexpected snapshot after clear: %s", after)
	}
}

func TestSessionBoundCancellationAndClose(t *testing.T) {
	started := make(chan struct{})
	it := New(&http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		close(started)
		<-req.Context().Done()
		return nil, req.Context().Err()
	})})

	snap := it.SessionSnapshot()
	errCh := make(chan error, 1)
	go func() {
		_, err := it.PlayerWithSessionBound(context.Background(), models.ClientWebRemix, "dQw4w9WgXcQ", "", nil, "", "", snap, "", false)
		errCh <- err
	}()
	<-started
	it.SetDataSyncID("switched-account")
	select {
	case err := <-errCh:
		if !errors.Is(err, ErrSessionChanged) {
			t.Fatalf("expected ErrSessionChanged, got %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("session-bound request was not cancelled on session change")
	}

	// Close() cancels active request with ErrClosed and rejects future NoRedirectClient
	started2 := make(chan struct{})
	it2 := New(&http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		close(started2)
		<-req.Context().Done()
		return nil, req.Context().Err()
	})})
	snap2 := it2.SessionSnapshot()
	errCh2 := make(chan error, 1)
	go func() {
		_, err := it2.PlayerWithSessionBound(context.Background(), models.ClientWebRemix, "dQw4w9WgXcQ", "", nil, "", "", snap2, "", false)
		errCh2 <- err
	}()
	<-started2
	it2.Close()
	select {
	case err := <-errCh2:
		if !errors.Is(err, ErrClosed) {
			t.Fatalf("expected ErrClosed, got %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("session-bound request was not cancelled on Close")
	}
	if _, err := it2.NoRedirectClient(); !errors.Is(err, ErrClosed) {
		t.Fatalf("NoRedirectClient after Close: got %v, want ErrClosed", err)
	}
}
