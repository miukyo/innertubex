//go:build unix || linux

package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

type browserRuntime struct {
	executable   string
	proxyURL     *url.URL
	profile      string
	cmd          *exec.Cmd
	toChild      *os.File
	fromChild    *os.File
	session      string
	pageTarget   string
	pageSessions map[string]struct{}
	sessMu       sync.Mutex
	nextID       atomic.Int64
	pendingMu    sync.Mutex
	pending      map[int64]chan map[string]any
	writeMu      sync.Mutex
	readerDone   chan struct{}
}

func newBrowserRuntime(executable string, proxyURL *url.URL) *browserRuntime {
	return &browserRuntime{
		executable:   executable,
		proxyURL:     proxyURL,
		pageSessions: make(map[string]struct{}),
		pending:      make(map[int64]chan map[string]any),
	}
}

func (b *browserRuntime) evaluate(ctx context.Context, script string) (string, error) {
	if b.cmd == nil {
		if err := b.start(ctx); err != nil {
			return "", err
		}
	}
	res, err := b.command(ctx, "Runtime.evaluate", map[string]any{
		"expression":    script,
		"returnByValue": true,
		"awaitPromise":  false,
	}, b.session)
	if err != nil {
		return "", err
	}
	if _, hasExc := res["exceptionDetails"]; hasExc {
		return "", errors.New("Browser JavaScript failed")
	}
	rObj, _ := res["result"].(map[string]any)
	if rObj == nil {
		return "", nil
	}
	if val, ok := rObj["value"]; ok && val != nil {
		return fmt.Sprint(val), nil
	}
	return "", nil
}

func (b *browserRuntime) start(ctx context.Context) error {
	binary := b.executable
	if binary == "" {
		binary = os.Getenv("INNERTUBEX_CHROMIUM")
	}
	if binary == "" {
		binary = "/usr/bin/chromium"
	}
	fi, err := os.Stat(binary)
	if !filepath.IsAbs(binary) || err != nil || fi.IsDir() || fi.Mode()&0o111 == 0 {
		return errors.New("Chromium unavailable: install Chromium or specify an absolute executable path")
	}
	if ufi, err := os.Stat("/usr/bin/unshare"); err != nil || ufi.Mode()&0o111 == 0 {
		return errors.New("Chromium requires Linux unshare for isolated networking")
	}
	args := []string{
		"-Un", "--map-current-user", binary,
		"--headless=new", "--disable-gpu", "--no-first-run", "--no-default-browser-check",
		"--disable-background-networking", "--disable-extensions", "--remote-debugging-pipe",
		"--user-agent=" + harnessUserAgent,
	}
	if b.proxyURL != nil {
		host := b.proxyURL.Hostname()
		port := b.proxyURL.Port()
		if host == "" || port == "" {
			return errors.New("Invalid browser proxy")
		}
		if _, err := strconv.Atoi(port); err != nil {
			return errors.New("Invalid browser proxy")
		}
		args = append(args, "--proxy-server=http://"+b.proxyURL.Host)
	}
	profile, err := os.MkdirTemp("", "innertubex-browser-*")
	if err != nil {
		return err
	}
	if err := os.Chmod(profile, 0o700); err != nil {
		_ = os.RemoveAll(profile)
		return err
	}
	b.profile = profile
	args = append(args, "--user-data-dir="+profile)

	toChildR, toChildW, err := os.Pipe()
	if err != nil {
		_ = b.Close()
		return err
	}
	fromChildR, fromChildW, err := os.Pipe()
	if err != nil {
		_ = toChildR.Close()
		_ = toChildW.Close()
		_ = b.Close()
		return err
	}
	// ExtraFiles[0] maps to child FD 3 (Chromium CDP read); ExtraFiles[1] maps to child FD 4 (CDP write).
	cmd := exec.Command("/usr/bin/unshare", args...)
	cmd.ExtraFiles = []*os.File{toChildR, fromChildW}
	cmd.Stdout = nil
	cmd.Stderr = nil
	if err := cmd.Start(); err != nil {
		_ = toChildR.Close()
		_ = toChildW.Close()
		_ = fromChildR.Close()
		_ = fromChildW.Close()
		_ = b.Close()
		return err
	}
	_ = toChildR.Close()
	_ = fromChildW.Close()
	b.cmd = cmd
	b.toChild = toChildW
	b.fromChild = fromChildR
	b.readerDone = make(chan struct{})
	go b.readMessages()

	targetRes, err := b.command(ctx, "Target.createTarget", map[string]any{"url": "about:blank"}, "")
	if err != nil {
		_ = b.Close()
		return err
	}
	target, _ := targetRes["targetId"].(string)
	b.pageTarget = target

	attRes, err := b.command(ctx, "Target.attachToTarget", map[string]any{"targetId": target, "flatten": true}, "")
	if err != nil {
		_ = b.Close()
		return err
	}
	sess, _ := attRes["sessionId"].(string)
	b.session = sess
	b.sessMu.Lock()
	b.pageSessions[sess] = struct{}{}
	b.sessMu.Unlock()

	for _, call := range []struct {
		m string
		p map[string]any
		s string
	}{
		{"Page.enable", map[string]any{}, b.session},
		{"Runtime.enable", map[string]any{}, b.session},
		{"Fetch.enable", fetchPatterns, b.session},
		{"Target.setAutoAttach", autoAttachParams, ""},
		{"Target.setAutoAttach", autoAttachParams, b.session},
		{"Page.navigate", map[string]any{"url": "https://www.youtube.com/robots.txt"}, b.session},
	} {
		if _, err := b.command(ctx, call.m, call.p, call.s); err != nil {
			_ = b.Close()
			return err
		}
	}
	navCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	for {
		val, err := b.evaluate(navCtx, "location.href === 'https://www.youtube.com/robots.txt' && document.readyState === 'complete'")
		if err != nil {
			_ = b.Close()
			return err
		}
		if val == "true" {
			break
		}
		t := time.NewTimer(50 * time.Millisecond)
		select {
		case <-t.C:
		case <-navCtx.Done():
			t.Stop()
			_ = b.Close()
			return navCtx.Err()
		}
	}
	_, err = b.evaluate(ctx, pageBoundTokenScript)
	if err != nil {
		_ = b.Close()
		return err
	}
	return nil
}

func (b *browserRuntime) command(ctx context.Context, method string, params map[string]any, targetSession string) (map[string]any, error) {
	id := b.nextID.Add(1)
	ch := make(chan map[string]any, 1)
	b.pendingMu.Lock()
	b.pending[id] = ch
	b.pendingMu.Unlock()
	defer func() {
		b.pendingMu.Lock()
		delete(b.pending, id)
		b.pendingMu.Unlock()
	}()
	if err := b.send(method, params, targetSession, id); err != nil {
		return nil, err
	}
	tCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	select {
	case resp, ok := <-ch:
		if !ok || resp == nil {
			return nil, errors.New("Browser pipe closed")
		}
		if _, hasErr := resp["error"]; hasErr {
			return nil, errors.New("Browser command failed: " + method)
		}
		res, _ := resp["result"].(map[string]any)
		if res == nil {
			res = map[string]any{}
		}
		return res, nil
	case <-tCtx.Done():
		return nil, tCtx.Err()
	}
}

func (b *browserRuntime) send(method string, params map[string]any, targetSession string, id int64) error {
	msg := map[string]any{"id": id, "method": method, "params": params}
	if targetSession != "" {
		msg["sessionId"] = targetSession
	}
	raw, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	if len(raw) > 12*1024*1024 {
		return errors.New("Browser command exceeds size limit")
	}
	b.writeMu.Lock()
	defer b.writeMu.Unlock()
	if b.toChild == nil {
		return errors.New("Browser pipe closed")
	}
	buf := append(raw, 0)
	_, err = b.toChild.Write(buf)
	return err
}

func (b *browserRuntime) readMessages() {
	defer close(b.readerDone)
	defer func() {
		b.pendingMu.Lock()
		for id, ch := range b.pending {
			close(ch)
			delete(b.pending, id)
		}
		b.pendingMu.Unlock()
	}()
	buf := make([]byte, 128*1024)
	size := 0
	tmp := make([]byte, 4096)
	for {
		n, err := b.fromChild.Read(tmp)
		for i := 0; i < n; i++ {
			if tmp[i] == 0 {
				if size > 0 {
					var msg map[string]any
					if json.Unmarshal(buf[:size], &msg) == nil {
						b.handle(msg)
					}
					size = 0
				}
			} else {
				if size >= len(buf) {
					return
				}
				buf[size] = tmp[i]
				size++
			}
		}
		if err != nil {
			return
		}
	}
}

func (b *browserRuntime) handle(resp map[string]any) {
	if rawID, ok := resp["id"].(float64); ok {
		id := int64(rawID)
		b.pendingMu.Lock()
		ch := b.pending[id]
		delete(b.pending, id)
		b.pendingMu.Unlock()
		if ch != nil {
			ch <- resp
		}
	}
	method, _ := resp["method"].(string)
	evSess, _ := resp["sessionId"].(string)
	params, _ := resp["params"].(map[string]any)
	if params == nil {
		return
	}
	switch method {
	case "Target.attachedToTarget":
		attached, _ := params["sessionId"].(string)
		if attached == "" {
			return
		}
		ti, _ := params["targetInfo"].(map[string]any)
		if ti != nil && ti["targetId"] == b.pageTarget {
			b.sessMu.Lock()
			b.pageSessions[attached] = struct{}{}
			b.sessMu.Unlock()
		}
		_ = b.send("Fetch.enable", fetchPatterns, attached, b.nextID.Add(1))
		_ = b.send("Target.setAutoAttach", autoAttachParams, attached, b.nextID.Add(1))
		_ = b.send("Runtime.runIfWaitingForDebugger", map[string]any{}, attached, b.nextID.Add(1))
	case "Fetch.requestPaused":
		id, _ := params["requestId"].(string)
		if id == "" {
			return
		}
		req, _ := params["request"].(map[string]any)
		b.sessMu.Lock()
		_, inPage := b.pageSessions[evSess]
		b.sessMu.Unlock()
		allowed := inPage && req != nil &&
			req["url"] == "https://www.youtube.com/robots.txt" &&
			req["method"] == "GET" &&
			params["resourceType"] == "Document"
		if allowed {
			_ = b.send("Fetch.fulfillRequest", map[string]any{
				"requestId":       id,
				"responseCode":    200,
				"responseHeaders": []map[string]string{{"name": "Content-Type", "value": "text/html; charset=utf-8"}},
				"body":            robotsBodyBase64,
			}, evSess, b.nextID.Add(1))
		} else {
			_ = b.send("Fetch.failRequest", map[string]any{
				"requestId":   id,
				"errorReason": "BlockedByClient",
			}, evSess, b.nextID.Add(1))
		}
	}
}

func (b *browserRuntime) Close() error {
	if b.toChild != nil {
		_ = b.toChild.Close()
		b.toChild = nil
	}
	if b.fromChild != nil {
		_ = b.fromChild.Close()
		b.fromChild = nil
	}
	if b.cmd != nil && b.cmd.Process != nil {
		_ = b.cmd.Process.Kill()
		_ = b.cmd.Wait()
	}
	if b.readerDone != nil {
		select {
		case <-b.readerDone:
		case <-time.After(2 * time.Second):
		}
		b.readerDone = nil
	}
	b.cmd = nil
	if b.profile != "" {
		err := os.RemoveAll(b.profile)
		b.profile = ""
		if err != nil {
			return errors.New("Browser profile cleanup failed")
		}
	}
	return nil
}

var (
	fetchPatterns = map[string]any{
		"patterns": []map[string]string{{"urlPattern": "*", "requestStage": "Request"}},
	}
	autoAttachParams = map[string]any{
		"autoAttach":             true,
		"flatten":                true,
		"waitForDebuggerOnStart": true,
	}
	robotsBodyBase64 = base64.StdEncoding.EncodeToString([]byte("<!doctype html><title></title>"))
)

const pageBoundTokenScript = `
var bgVmFunctions = null;
var poTokenMinter = null;
function loadBotGuard(challengeData) {
  var bgVm = window[challengeData.globalName];
  bgVmFunctions = null;
  if (!bgVm || !bgVm.a) throw new Error("BotGuard VM is unavailable");
  var vmLoad = bgVm.a(challengeData.program, function(asyncSnapshotFunction, shutdownFunction, passEventFunction, checkCameraFunction) {
    bgVmFunctions = { asyncSnapshotFunction: asyncSnapshotFunction, shutdownFunction: shutdownFunction,
      passEventFunction: passEventFunction, checkCameraFunction: checkCameraFunction };
  }, true, undefined, function() {}, [[], []], undefined, false,
    [function() {}, function() {}, function() {}, function() {}, function() {}]);
  return Promise.resolve(vmLoad).then(function() {
    return new Promise(function(resolve, reject) {
      var attempts = 0;
      var interval = setInterval(function() {
        if (bgVmFunctions && bgVmFunctions.asyncSnapshotFunction) { clearInterval(interval); resolve(bgVmFunctions); }
        else if (++attempts >= 10000) { clearInterval(interval); reject(new Error("Timed out waiting for BotGuard snapshot")); }
      }, 1);
    });
  });
}
function snapshot(vmFunctions, webPoSignalOutput) {
  return new Promise(function(resolve, reject) {
    try { vmFunctions.asyncSnapshotFunction(function(response) { resolve(response); },
      [undefined, undefined, webPoSignalOutput, undefined]); } catch (error) { reject(error); }
  });
}
function runBotGuard(challengeData) {
  var interpreter = challengeData.interpreterJavascript.privateDoNotAccessOrElseSafeScriptWrappedValue;
  if (!interpreter) throw new Error("BotGuard interpreter is unavailable");
  new Function(interpreter)();
  var webPoSignalOutput = [];
  return loadBotGuard({ globalName: challengeData.globalName, program: challengeData.program })
    .then(function(vmFunctions) { return snapshot(vmFunctions, webPoSignalOutput); })
    .then(function(response) { return { webPoSignalOutput: webPoSignalOutput, botguardResponse: response }; });
}
async function createPoTokenMinter(webPoSignalOutput, integrityToken) {
  var getMinter = webPoSignalOutput[0];
  if (typeof getMinter !== "function") throw new Error("BotGuard minter factory is unavailable");
  poTokenMinter = await getMinter(integrityToken);
  if (typeof poTokenMinter !== "function") throw new Error("BotGuard minter is unavailable");
}
async function obtainPoToken(identifier) {
  if (!poTokenMinter) throw new Error("BotGuard minter has not been initialized");
  var result = await poTokenMinter(identifier);
  if (!(result instanceof Uint8Array)) throw new Error("BotGuard returned an invalid token");
  return result;
}
`
