package jsonbody

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/humatest"
)

// The accepted and refused tables are the ADR-0025 D2 rule; the raw refresh
// handlers pin the same table on their own routes
// (internal/core/auth/handlers/refresh_media_type_test.go).
var accepted = [][]string{
	{"application/json"},
	{"application/json; charset=utf-8"},
	{"application/json;charset=UTF-8"},
	{"Application/JSON"},
}

var refused = map[string][]string{
	"missing":             nil,
	"empty":               {""},
	"text/plain":          {"text/plain"},
	"text/plain utf-8":    {"text/plain;charset=UTF-8"},
	"urlencoded form":     {"application/x-www-form-urlencoded"},
	"multipart form":      {"multipart/form-data; boundary=x"},
	"list json first":     {"application/json, text/plain"},
	"list json last":      {"text/plain, application/json"},
	"structured suffix":   {"application/problem+json"},
	"json-seq":            {"application/json-seq"},
	"prefix":              {"application/jsonx"},
	"malformed parameter": {"application/json; charset"},
	"two headers":         {"application/json", "text/plain"},
	"two json headers":    {"application/json", "application/json"},
}

func TestIsJSON(t *testing.T) {
	for _, values := range accepted {
		if !IsJSON(values) {
			t.Errorf("IsJSON(%q) = false, want true", values)
		}
	}
	for name, values := range refused {
		if IsJSON(values) {
			t.Errorf("%s: IsJSON(%q) = true, want false", name, values)
		}
	}
}

type probeInput struct {
	Body struct {
		Value string `json:"value"`
	}
}

type probeOutput struct {
	SetCookie string `header:"Set-Cookie"`
	Body      struct {
		OK bool `json:"ok"`
	}
}

// probeAPI registers one operation guarded by Require that answers a cookie,
// as the sign-in routes do, and counts the calls that reach it.
func probeAPI(t *testing.T) (humatest.TestAPI, *int) {
	t.Helper()
	_, api := humatest.New(t, huma.DefaultConfig("test", "1.0.0"))
	calls := 0
	huma.Register(api, huma.Operation{
		OperationID: "probe",
		Method:      http.MethodPost,
		Path:        "/probe",
		Middlewares: huma.Middlewares{Require(api)},
	}, func(_ context.Context, in *probeInput) (*probeOutput, error) {
		calls++
		out := &probeOutput{SetCookie: "orkestra_cookie=rt; HttpOnly"}
		out.Body.OK = in.Body.Value == "x"
		return out, nil
	})
	return api, &calls
}

func post(api humatest.TestAPI, contentTypes []string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/probe", strings.NewReader(`{"value":"x"}`))
	for _, ct := range contentTypes {
		req.Header.Add("Content-Type", ct)
	}
	rec := httptest.NewRecorder()
	api.Adapter().ServeHTTP(rec, req)
	return rec
}

func TestRequire_RefusesBeforeTheHandler(t *testing.T) {
	for name, values := range refused {
		t.Run(name, func(t *testing.T) {
			api, calls := probeAPI(t)
			rec := post(api, values)
			if rec.Code != http.StatusUnsupportedMediaType {
				t.Fatalf("status %d, want 415 (%s)", rec.Code, rec.Body.String())
			}
			if *calls != 0 {
				t.Fatal("the handler ran: the body was read")
			}
			if sc := rec.Header().Values("Set-Cookie"); len(sc) != 0 {
				t.Fatalf("Set-Cookie %q on a refusal", sc)
			}
		})
	}
}

// Control: the same body as JSON goes through to the handler.
func TestRequire_LetsJSONThrough(t *testing.T) {
	for _, values := range accepted {
		api, calls := probeAPI(t)
		rec := post(api, values)
		if rec.Code != http.StatusOK || *calls != 1 || !strings.Contains(rec.Body.String(), `"ok":true`) {
			t.Fatalf("%q: status %d, calls %d, body %s", values, rec.Code, *calls, rec.Body.String())
		}
	}
}

// readCounter records whether anything read the request body.
type readCounter struct {
	r     *strings.Reader
	reads int
}

func (c *readCounter) Read(p []byte) (int, error) {
	c.reads++
	return c.r.Read(p)
}

// The refusal happens before the body is read, not merely before the handler.
func TestRequire_DoesNotReadARefusedBody(t *testing.T) {
	api, _ := probeAPI(t)
	body := &readCounter{r: strings.NewReader(`{"value":"x"}`)}
	req := httptest.NewRequest(http.MethodPost, "/probe", body)
	req.Header.Set("Content-Type", "text/plain")
	rec := httptest.NewRecorder()
	api.Adapter().ServeHTTP(rec, req)
	if rec.Code != http.StatusUnsupportedMediaType || body.reads != 0 {
		t.Fatalf("status %d, body reads %d; want 415 and no read", rec.Code, body.reads)
	}
}
