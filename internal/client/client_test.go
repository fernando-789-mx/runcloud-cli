package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

const token = "tok-SECRET-123"

func newTest(t *testing.T, h http.HandlerFunc) (*Client, *[]time.Duration) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	c := New(srv.URL+"/", token, srv.Client())
	var slept []time.Duration
	c.Sleep = func(_ context.Context, d time.Duration) error { slept = append(slept, d); return nil }
	return c, &slept
}

func TestRequestShape(t *testing.T) {
	var got *http.Request
	var body []byte
	c, _ := newTest(t, func(w http.ResponseWriter, r *http.Request) {
		got = r
		body, _ = io.ReadAll(r.Body)
		fmt.Fprint(w, `{"id":1}`)
	})
	resp, err := c.Do(context.Background(), "POST", "/servers/12/databases", url.Values{"a": {"b c"}}, map[string]any{"name": "shop"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Method != "POST" || got.URL.Path != "/servers/12/databases" || got.URL.Query().Get("a") != "b c" {
		t.Errorf("request line: %s %s", got.Method, got.URL)
	}
	if got.Header.Get("Authorization") != "Bearer "+token || got.Header.Get("Accept") != "application/json" || got.Header.Get("Content-Type") != "application/json" {
		t.Errorf("headers: %v", got.Header)
	}
	if string(body) != `{"name":"shop"}` {
		t.Errorf("body: %s", body)
	}
	if resp.Status != 200 || string(resp.Body) != `{"id":1}` {
		t.Errorf("response: %+v", resp)
	}
}

func TestNoBodyWhenNil(t *testing.T) {
	c, _ := newTest(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if len(b) != 0 {
			t.Errorf("unexpected body %q", b)
		}
		w.WriteHeader(204)
	})
	resp, err := c.Do(context.Background(), "DELETE", "/x", nil, nil)
	if err != nil || resp.Status != 204 {
		t.Fatalf("%+v %v", resp, err)
	}
}

func TestStatusMapping(t *testing.T) {
	cases := map[int]string{
		400: KindHTTP, 401: KindAuth, 403: KindForbidden, 404: KindNotFound, 409: KindHTTP,
		422: KindValidation, 500: KindServer, 502: KindServer, 503: KindServer,
	}
	for status, kind := range cases {
		c, _ := newTest(t, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
			fmt.Fprint(w, `{"message":"nope","errors":{"name":["taken"]}}`)
		})
		_, err := c.Do(context.Background(), "GET", "/x", nil, nil)
		var e *APIError
		if !errors.As(err, &e) {
			t.Fatalf("%d: want APIError, got %v", status, err)
		}
		if e.Kind != kind || e.Status != status || e.Message != "nope" {
			t.Errorf("%d: got %+v", status, e)
		}
		if d, ok := e.Details.(map[string]any); !ok || d["errors"] == nil {
			t.Errorf("%d: details lost: %#v", status, e.Details)
		}
	}
}

func TestHTMLErrorBody(t *testing.T) {
	c, _ := newTest(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(502)
		fmt.Fprint(w, "<html><body>"+strings.Repeat("x", 2000)+"</body></html>")
	})
	_, err := c.Do(context.Background(), "GET", "/x", nil, nil)
	var e *APIError
	if !errors.As(err, &e) || e.Kind != KindServer || e.Message != "Bad Gateway" {
		t.Fatalf("got %v", err)
	}
	if s, ok := e.Details.(string); !ok || len(s) > 520 || !strings.HasPrefix(s, "<html>") {
		t.Errorf("details should be truncated text, got %#v", e.Details)
	}
}

func TestRetryThenSuccess(t *testing.T) {
	calls := 0
	c, slept := newTest(t, func(w http.ResponseWriter, _ *http.Request) {
		calls++
		if calls < 3 {
			if calls == 1 {
				w.Header().Set("Retry-After", "7")
			}
			w.WriteHeader(429)
			return
		}
		fmt.Fprint(w, `{"ok":true}`)
	})
	resp, err := c.Do(context.Background(), "GET", "/x", nil, nil)
	if err != nil || string(resp.Body) != `{"ok":true}` {
		t.Fatalf("%v %v", resp, err)
	}
	if calls != 3 {
		t.Errorf("calls = %d", calls)
	}
	if len(*slept) != 2 || (*slept)[0] != 7*time.Second || (*slept)[1] != 2*time.Second {
		t.Errorf("waits = %v, want [7s 2s]", *slept)
	}
}

func TestRetryExhausted(t *testing.T) {
	calls := 0
	c, slept := newTest(t, func(w http.ResponseWriter, _ *http.Request) {
		calls++
		w.Header().Set("Retry-After", "100000")
		w.WriteHeader(429)
		fmt.Fprint(w, `{"message":"Too Many Attempts."}`)
	})
	_, err := c.Do(context.Background(), "GET", "/x", nil, nil)
	var e *APIError
	if !errors.As(err, &e) || e.Kind != KindRateLimit || e.Status != 429 || e.Message != "Too Many Attempts." {
		t.Fatalf("got %v", err)
	}
	if calls != 4 {
		t.Errorf("calls = %d, want 1 + 3 retries", calls)
	}
	for _, d := range *slept {
		if d > 60*time.Second {
			t.Errorf("wait %v exceeds the cap", d)
		}
	}
}

func TestNetworkErrorHidesToken(t *testing.T) {
	c := New("http://127.0.0.1:1/"+token, token, &http.Client{Timeout: time.Second})
	_, err := c.Do(context.Background(), "GET", "/x", nil, nil)
	var e *APIError
	if !errors.As(err, &e) || e.Kind != KindNetwork {
		t.Fatalf("got %v", err)
	}
	if strings.Contains(e.Message, token) {
		t.Errorf("token leaked into the error: %s", e.Message)
	}
}

func pageHandler(t *testing.T, total int, withMeta bool, seen *[]string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		*seen = append(*seen, r.URL.RawQuery)
		var page int
		fmt.Sscan(r.URL.Query().Get("page"), &page)
		out := map[string]any{"data": []map[string]int{{"id": page*10 + 1}, {"id": page*10 + 2}}}
		if withMeta {
			out["meta"] = map[string]any{"pagination": map[string]int{"current_page": page, "total_pages": total}}
		}
		json.NewEncoder(w).Encode(out)
	}
}

func TestListAllWalksPages(t *testing.T) {
	var seen []string
	c, _ := newTest(t, pageHandler(t, 3, true, &seen))
	out, err := c.ListAll(context.Background(), "/servers", url.Values{"search": {"x"}}, "perPage", 40)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Data []struct{ ID int } `json:"data"`
	}
	if json.Unmarshal(out, &got) != nil || len(got.Data) != 6 || got.Data[0].ID != 11 || got.Data[5].ID != 32 {
		t.Fatalf("merged: %s", out)
	}
	if len(seen) != 3 || !strings.Contains(seen[0], "perPage=40") || !strings.Contains(seen[0], "search=x") || !strings.Contains(seen[2], "page=3") {
		t.Errorf("queries: %v", seen)
	}
}

func TestListAllStopsWithoutPaginationBlock(t *testing.T) {
	var seen []string
	c, _ := newTest(t, pageHandler(t, 99, false, &seen))
	out, err := c.ListAll(context.Background(), "/servers", nil, "perPage", 40)
	if err != nil {
		t.Fatal(err)
	}
	if len(seen) != 1 {
		t.Fatalf("made %d requests, want 1", len(seen))
	}
	if !strings.Contains(string(out), `"id":11`) {
		t.Errorf("first page lost: %s", out)
	}
}

func TestListAllStopsOnEmptyPage(t *testing.T) {
	calls := 0
	c, _ := newTest(t, func(w http.ResponseWriter, _ *http.Request) {
		calls++
		data := `[{"id":1}]`
		if calls > 1 {
			data = `[]`
		}
		fmt.Fprintf(w, `{"data":%s,"meta":{"pagination":{"current_page":%d,"total_pages":1000000}}}`, data, calls)
	})
	if _, err := c.ListAll(context.Background(), "/x", nil, "perPage", 40); err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Errorf("calls = %d, want 2", calls)
	}
}

func TestListAllPassesThroughNonListReply(t *testing.T) {
	c, _ := newTest(t, func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, `{"id":5,"name":"x"}`) })
	out, err := c.ListAll(context.Background(), "/x", nil, "perPage", 40)
	if err != nil || string(out) != `{"id":5,"name":"x"}` {
		t.Fatalf("%s %v", out, err)
	}
}

func TestRedirectsAreNotFollowed(t *testing.T) {
	hits := 0
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits++ }))
	defer other.Close()
	for _, status := range []int{301, 302, 307, 308} {
		c, _ := newTest(t, func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, other.URL+"/elsewhere", status)
		})
		_, err := c.Do(context.Background(), "POST", "/x", nil, map[string]any{"a": 1})
		var e *APIError
		if !errors.As(err, &e) || e.Status != status {
			t.Errorf("%d: want an error carrying the redirect status, got %v", status, err)
		}
	}
	if hits != 0 {
		t.Errorf("%d request(s) followed a redirect", hits)
	}
}

// The default client must not take a proxy from the environment.
func TestDefaultClientIgnoresProxyEnvironment(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1")
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
	t.Setenv("ALL_PROXY", "http://127.0.0.1:1")
	c := New("https://example.invalid", token, nil)
	tr, ok := c.http.Transport.(*http.Transport)
	if !ok || tr.Proxy != nil {
		t.Fatalf("default transport must have no proxy function, got %T", c.http.Transport)
	}
	if c.http.CheckRedirect == nil {
		t.Fatal("default client must refuse redirects")
	}
}

func TestListAllFailsRatherThanReturnPartialList(t *testing.T) {
	calls := 0
	c, _ := newTest(t, func(w http.ResponseWriter, _ *http.Request) {
		calls++
		if calls == 2 {
			fmt.Fprint(w, `<html>maintenance</html>`)
			return
		}
		fmt.Fprintf(w, `{"data":[{"id":%d}],"meta":{"pagination":{"current_page":%d,"total_pages":3}}}`, calls, calls)
	})
	out, err := c.ListAll(context.Background(), "/x", nil, "perPage", 40)
	if err == nil {
		t.Fatalf("want an error, got a partial list: %s", out)
	}
}

func TestListAllFailsWhenPagesNeverEnd(t *testing.T) {
	calls := 0
	c, _ := newTest(t, func(w http.ResponseWriter, _ *http.Request) {
		calls++
		fmt.Fprintf(w, `{"data":[{"id":1}],"meta":{"pagination":{"current_page":%d,"total_pages":1000000}}}`, calls)
	})
	if _, err := c.ListAll(context.Background(), "/x", nil, "perPage", 40); err == nil {
		t.Fatal("want an error when the list never ends")
	}
	if calls != maxPages {
		t.Errorf("calls = %d, want the cap of %d", calls, maxPages)
	}
}
