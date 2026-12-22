// Package upstream — HTTP-клиент к API Почты России.
package upstream

import (
	"context"
	"errors"
	"net"
	"net/http"
	"strings"
	"time"
)

// Client — клиент к upstream: пул соединений, таймауты, один ретрай
// на connect-error, всегда Accept-Encoding: identity (в кэш и клиенту
// идут несжатые байты).
type Client struct {
	http *http.Client
	base string
}

// New — клиент с базовым URL upstream.
func New(base string) *Client {
	transport := &http.Transport{
		DialContext:           (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
		TLSHandshakeTimeout:   5 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
		MaxIdleConns:          32,
		MaxIdleConnsPerHost:   8,
		IdleConnTimeout:       60 * time.Second,
	}
	return &Client{
		// CheckRedirect: 3xx передаётся клиенту как есть — решение о
		// переходе принимает вызывающий, а не прокси.
		http: &http.Client{
			Transport:     transport,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		base: strings.TrimRight(base, "/"),
	}
}

// Fetch — method path?query (GET для основного пути, HEAD для no-store
// passthrough). Возвращает ответ; тело закрывает вызывающий.
func (c *Client) Fetch(ctx context.Context, method, path, query string) (*http.Response, error) {
	url := c.base + path
	if query != "" {
		url += "?" + query
	}
	var resp *http.Response
	var err error
	for attempt := 0; ; attempt++ {
		req, e := http.NewRequestWithContext(ctx, method, url, nil)
		if e != nil {
			return nil, e
		}
		req.Header.Set("Accept-Encoding", "identity")
		resp, err = c.http.Do(req)
		if err == nil {
			return resp, nil
		}
		if attempt == 1 || !isConnectError(err) {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// isConnectError — транспортная ошибка установки соединения (dial-level),
// кандидат на ретрай; таймауты ответа и отмены контекста не ретраятся.
func isConnectError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var opErr *net.OpError
	return errors.As(err, &opErr)
}
