package forgejo

// ErrorResponse is what every generated SDK method returns when the server
// answers >= 400. The CLI renders it (fj/pkg/cmd/errors.go), and it can only do
// so honestly if the type carries the status and the body as they arrived —
// issue #178: a server-side git failure was indistinguishable from a client
// failure because the status existed only as text inside a sentence and the raw
// bytes were dropped after JSON unwrapping.

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A server whose git broke answers a 500 whose body is a git message, with the
// trailing newline Forgejo writes.
const gitBody = "{\"errors\":[\"exit status 128 - error: Could not read da7c4ca3f4d1b6f0d5a4\"]}\n"

func serveError(t *testing.T, status int, body string) *http.Response {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)

	resp, err := http.Get(srv.URL + "/api/v1/repos/tibrez/rhesadox/pulls")
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

// TestHandleErrorCarriesStatusAndBody: the status is a field the CLI can name,
// and the body survives byte-for-byte (the newline included — dropping it here
// would make the CLI's rendering lie about what the server sent).
func TestHandleErrorCarriesStatusAndBody(t *testing.T) {
	resp := serveError(t, http.StatusInternalServerError, gitBody)

	err := handleError(resp)
	var e *ErrorResponse
	if !errors.As(err, &e) {
		t.Fatalf("handleError returned %T, want *ErrorResponse", err)
	}
	if got := e.Status(); got != 500 {
		t.Errorf("Status() = %d, want 500 (the origin marker depends on it)", got)
	}
	if string(e.RawBody) != gitBody {
		t.Errorf("RawBody = %q, want the response byte-for-byte: %q", e.RawBody, gitBody)
	}
	// Message is the JSON body's message field when the body is JSON.
	if strings.Contains(e.Message, "\n") {
		t.Errorf("Message keeps a newline (%q): it would render as a blank line and look like a second body print", e.Message)
	}
	if e.Response != resp {
		t.Error("Response not carried — the CLI cannot name the method/path without it")
	}
	if e.Response.Request == nil || e.Response.Request.Method != http.MethodGet {
		t.Error("Response.Request lost — the CLI cannot show which request failed")
	}
}

// TestErrorMessageIsTrimmed: the trailing newline the server writes must not
// survive into the message, where it reads as a blank line / a body printed
// twice (#178).
func TestErrorMessageIsTrimmed(t *testing.T) {
	resp := serveError(t, http.StatusNotFound, "{\"message\":\"The target couldn't be found.\"}\n")
	e, ok := handleError(resp).(*ErrorResponse)
	if !ok {
		t.Fatal("expected *ErrorResponse")
	}
	if e.Message != "The target couldn't be found." {
		t.Errorf("Message = %q, want the value with no surrounding whitespace", e.Message)
	}
}

// TestErrorStringStaysReadable: an SDK consumer that prints the error (not the
// CLI) still gets method, URL, status and message. The CLI's rendering is a
// different, richer shape; this one is the library's own.
func TestErrorStringStaysReadable(t *testing.T) {
	resp := serveError(t, http.StatusForbidden, "{\"message\":\"issue is closed\"}")
	e, ok := handleError(resp).(*ErrorResponse)
	if !ok {
		t.Fatal("expected *ErrorResponse")
	}
	s := e.Error()
	for _, want := range []string{"GET", "/api/v1/repos/tibrez/rhesadox/pulls", "403", "issue is closed"} {
		if !strings.Contains(s, want) {
			t.Errorf("Error() = %q, missing %q", s, want)
		}
	}
}

// TestStatusWithoutResponse: Status() is safe on a hand-built ErrorResponse
// (0), never a panic — a rendering path must not crash on the thing it renders.
func TestStatusWithoutResponse(t *testing.T) {
	e := &ErrorResponse{Message: "no response"}
	if got := e.Status(); got != 0 {
		t.Errorf("Status() = %d, want 0 when there is no response", got)
	}
	var nilErr *ErrorResponse
	if got := nilErr.Status(); got != 0 {
		t.Errorf("Status() on a nil receiver = %d, want 0", got)
	}
}
