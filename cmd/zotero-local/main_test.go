package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/zydtiger/zotero-local/internal/zotero"
)

func TestUsageIncludesAttachmentKey(t *testing.T) {
	var buf bytes.Buffer
	printUsage(&buf)
	if !strings.Contains(buf.String(), "zotero-local fulltext ATTACHMENT_KEY") {
		t.Fatalf("expected usage to mention fulltext ATTACHMENT_KEY, got:\n%s", buf.String())
	}
}

func TestCLIHelpAndUnknownFlagsNeverHitAPI(t *testing.T) {
	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		http.Error(w, "unexpected API call", http.StatusInternalServerError)
	}))
	defer srv.Close()
	client := zotero.NewClient(srv.URL)

	helpCases := []struct {
		cmd  string
		args []string
	}{
		{"research", []string{"-h"}},
		{"research", []string{"--help"}},
		{"inspect", []string{"--help"}},
		{"inspect", []string{"ITEM1", "--help"}},
		{"item", []string{"--help"}},
		{"children", []string{"-h"}},
		{"fulltext", []string{"--help"}},
		{"subset", []string{"--help"}},
		{"collections", []string{"--help"}},
		{"tags", []string{"-h"}},
		{"doiindex", []string{"--help"}},
		{"itemtypes", []string{"-h"}},
		{"target", []string{"--help"}},
		{"duplicate", []string{"--help"}},
		{"prepare", []string{"--help"}},
		{"import", []string{"--help"}},
	}
	for _, tc := range helpCases {
		_, err := dispatch(client, tc.cmd, tc.args)
		if !errors.Is(err, flag.ErrHelp) {
			t.Fatalf("%s %v: expected flag.ErrHelp, got %v", tc.cmd, tc.args, err)
		}
	}

	unknownFlagCases := []struct {
		cmd  string
		args []string
	}{
		{"research", []string{"-q", "ai", "--bogus"}},
		{"inspect", []string{"ITEM1", "--bogus"}},
		{"item", []string{"--bogus"}},
		{"item", []string{"ITEM1", "--bogus"}},
		{"children", []string{"--bogus"}},
		{"fulltext", []string{"--bogus"}},
		{"subset", []string{"ITEM1", "--bogus"}},
		{"target", []string{"--bogus"}},
		{"duplicate", []string{"--title", "x", "--bogus"}},
	}
	for _, tc := range unknownFlagCases {
		_, err := dispatch(client, tc.cmd, tc.args)
		if err == nil || errors.Is(err, flag.ErrHelp) {
			t.Fatalf("%s %v: expected flag parse error, got %v", tc.cmd, tc.args, err)
		}
	}

	if hits != 0 {
		t.Fatalf("expected 0 HTTP requests for help/unknown flags, got %d", hits)
	}
}

func TestCLIRejectsUnexpectedPositionalArgs(t *testing.T) {
	client := zotero.NewClient("http://127.0.0.1:1")

	cases := []struct {
		cmd  string
		args []string
	}{
		{"research", []string{"extra", "-q", "ai"}},
		{"duplicate", []string{"--doi", "10.1000/abc", "extra"}},
		{"prepare", []string{"--metadata", "a.json", "--pdf", "a.pdf", "--output", "b.json", "extra"}},
		{"import", []string{"--metadata", "a.json", "--pdf", "a.pdf", "extra"}},
		{"collections", []string{"extra"}},
		{"tags", []string{"extra"}},
		{"doiindex", []string{"extra"}},
		{"itemtypes", []string{"extra"}},
		{"target", []string{"extra"}},
		{"duplicate", []string{}},
	}
	for _, tc := range cases {
		_, err := dispatch(client, tc.cmd, tc.args)
		if err == nil {
			t.Fatalf("%s %v: expected error for invalid args", tc.cmd, tc.args)
		}
	}
}

func TestCLIFlagInterspersingAndDuplicateDOIOnly(t *testing.T) {
	var fulltextRequested bool
	var dupQueries []string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/users/0/items/ITEM1":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"key":  "ITEM1",
				"data": map[string]any{"key": "ITEM1", "itemType": "journalArticle", "title": "Paper"},
			})
		case "/api/users/0/items/ITEM1/children":
			_ = json.NewEncoder(w).Encode([]any{
				map[string]any{"key": "ATT1", "data": map[string]any{"key": "ATT1", "itemType": "attachment", "contentType": "application/pdf"}},
			})
		case "/api/users/0/items/ATT1/fulltext":
			fulltextRequested = true
			_ = json.NewEncoder(w).Encode(map[string]any{"content": "hello"})
		case "/api/users/0/items":
			q := r.URL.Query().Get("q")
			dupQueries = append(dupQueries, q)
			if q == "10.1000/only-doi" {
				_ = json.NewEncoder(w).Encode([]any{
					map[string]any{"key": "ITEM1", "data": map[string]any{"key": "ITEM1", "itemType": "journalArticle", "title": "Paper", "DOI": "10.1000/only-doi"}},
				})
				return
			}
			_ = json.NewEncoder(w).Encode([]any{})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client := zotero.NewClient(srv.URL)

	// Trailing --fulltext after positional KEY works.
	res, err := dispatch(client, "inspect", []string{"ITEM1", "--fulltext"})
	if err != nil {
		t.Fatalf("inspect ITEM1 --fulltext failed: %v", err)
	}
	if !fulltextRequested {
		t.Fatalf("expected trailing --fulltext to trigger fulltext fetch")
	}
	if res.(map[string]any)["status"] != "ok" {
		t.Fatalf("unexpected inspect response: %+v", res)
	}

	// duplicate with --doi alone works without --title.
	dupRes, err := dispatch(client, "duplicate", []string{"--doi", "10.1000/only-doi"})
	if err != nil {
		t.Fatalf("duplicate --doi failed: %v", err)
	}
	dm := dupRes.(map[string]any)
	if dm["status"] != "duplicate" {
		t.Fatalf("expected duplicate status, got %+v", dm)
	}
	if len(dupQueries) != 1 || dupQueries[0] != "10.1000/only-doi" {
		t.Fatalf("expected single DOI query, got %v", dupQueries)
	}
}
