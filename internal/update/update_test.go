package update

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCheck(t *testing.T) {
	status, tag, page := 200, "v1.3.0", pages+"tag/v1.3.0"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		fmt.Fprintf(w, `{"tag_name":%q,"html_url":%q}`, tag, page)
	}))
	defer srv.Close()
	if r, err := check(t.Context(), srv.URL, "1.2.9"); err != nil || r == nil || r.Version != "1.3.0" || r.URL != page {
		t.Errorf("newer: %+v, %v", r, err)
	}
	if r, err := check(t.Context(), srv.URL, "1.3.0"); err != nil || r != nil {
		t.Errorf("same: %+v, %v", r, err)
	}
	page = "https://evil.example/"
	if r, _ := check(t.Context(), srv.URL, "1.2.9"); r == nil || r.URL != pages {
		t.Errorf("foreign page: %+v", r)
	}
	if status = 404; true {
		if r, err := check(t.Context(), srv.URL, "1.0.0"); err != nil || r != nil {
			t.Errorf("no releases: %+v, %v", r, err)
		}
	}
	status = 500
	if _, err := check(t.Context(), srv.URL, "1.0.0"); err == nil {
		t.Error("want an error")
	}
}
