//go:build !unix && !linux

package main

import (
	"context"
	"errors"
	"net/url"
)

type browserRuntime struct{}

func newBrowserRuntime(_ string, _ *url.URL) *browserRuntime { return &browserRuntime{} }

func (b *browserRuntime) evaluate(_ context.Context, _ string) (string, error) {
	return "", errors.New("Chromium unavailable: browser PO token runtime requires Linux unshare")
}

func (b *browserRuntime) Close() error { return nil }
