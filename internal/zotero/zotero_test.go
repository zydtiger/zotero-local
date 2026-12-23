package zotero

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func makeTempPDF(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "paper.pdf")
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestNormalizeDOIAndTitleNFKD(t *testing.T) {
	if got := NormalizeDOI("https://dx.doi.org/10.1000/XYZ-1/"); got != "10.1000/xyz-1" {
		t.Fatalf("unexpected DOI: %q", got)
	}
	if got := NormalizeTitle("  Élan: A — Study! "); got != "e lan a study" && got != "elan a study" {
		// NFKD splits É into E + combining acute accent; nonAlnumRe strips combining accent leaving "e lan" or "elan".
		t.Fatalf("unexpected title: %q", got)
	}
	if NormalizeTitle("Café: Model") != NormalizeTitle("Cafe\u0301 Model") {
		t.Fatalf("expected composed and decomposed Unicode titles to match")
	}
}

func TestTargetValidationShapesAndSecurity(t *testing.T) {
	cases := []struct {
		name    string
		payload map[string]any
		want    *Target
	}{
		{
			name: "real zotero 7 root selection",
			payload: map[string]any{
				"libraryID": 1, "libraryName": "My Library",
				"libraryEditable": true, "filesEditable": true, "editable": true,
				"id": nil, "name": "My Library",
				"targets": []any{
					map[string]any{"id": "L1", "name": "My Library", "filesEditable": true, "level": 0},
					map[string]any{"id": "C42", "name": "AI Papers", "filesEditable": true, "level": 1},
					map[string]any{"id": "G9", "name": "Shared Group", "filesEditable": true, "level": 0},
				},
			},
			want: &Target{ID: "L1", Name: "My Library"},
		},
		{
			name: "real zotero 7 subcollection integer id",
			payload: map[string]any{
				"libraryID": 1, "libraryName": "My Library",
				"libraryEditable": true, "filesEditable": true, "editable": true,
				"id": 42, "name": "AI Papers",
				"targets": []any{
					map[string]any{"id": "L1", "name": "My Library", "filesEditable": true, "level": 0},
					map[string]any{"id": "C42", "name": "AI Papers", "filesEditable": true, "level": 1},
				},
			},
			want: &Target{ID: "C42", Name: "My Library / AI Papers"},
		},
		{
			name: "real zotero 7 subcollection C-prefixed id",
			payload: map[string]any{
				"libraryID": 1, "libraryName": "My Library",
				"libraryEditable": true, "filesEditable": true, "editable": true,
				"id": "C42", "name": "AI Papers",
				"targets": []any{
					map[string]any{"id": "L1", "name": "My Library", "filesEditable": true, "level": 0},
					map[string]any{"id": "C42", "name": "AI Papers", "filesEditable": true, "level": 1},
				},
			},
			want: &Target{ID: "C42", Name: "My Library / AI Papers"},
		},
		{
			name: "modern library with collection",
			payload: map[string]any{
				"editable": true, "filesEditable": true,
				"libraryID": 1, "libraryType": "user", "libraryName": "My Library",
				"collectionID": 42, "collectionName": "AI Papers",
			},
			want: &Target{ID: "library:1/collection:42", Name: "My Library / AI Papers"},
		},
		{
			name: "legacy target list",
			payload: map[string]any{
				"editable": true, "filesEditable": true,
				"libraryID": 0, "id": "C7", "name": "Inbox",
				"targets": []any{map[string]any{"id": "C7", "filesEditable": true}},
			},
			want: &Target{ID: "C7", Name: "Inbox"},
		},
		{
			name: "group library rejected",
			payload: map[string]any{
				"editable": true, "filesEditable": true,
				"libraryID": 9, "libraryType": "group", "libraryName": "Shared",
			},
			want: nil,
		},
		{
			name: "group target id rejected",
			payload: map[string]any{
				"editable": true, "filesEditable": true, "libraryEditable": true,
				"libraryID": 1, "libraryName": "Shared", "id": "G9", "name": "Shared",
				"targets": []any{map[string]any{"id": "G9", "name": "Shared", "filesEditable": true}},
			},
			want: nil,
		},
		{
			name: "feed target id rejected",
			payload: map[string]any{
				"editable": true, "filesEditable": true, "libraryEditable": true,
				"libraryID": 1, "libraryName": "Feeds", "id": "F3", "name": "Feed",
				"targets": []any{map[string]any{"id": "F3", "name": "Feed", "filesEditable": true}},
			},
			want: nil,
		},
		{
			name: "libraryEditable false rejected",
			payload: map[string]any{
				"editable": true, "filesEditable": true, "libraryEditable": false,
				"libraryID": 1, "libraryName": "My Library", "id": nil, "name": "My Library",
				"targets": []any{map[string]any{"id": "L1", "name": "My Library", "filesEditable": true}},
			},
			want: nil,
		},
		{
			name: "target entry filesEditable false rejected",
			payload: map[string]any{
				"editable": true, "filesEditable": true, "libraryEditable": true,
				"libraryID": 1, "libraryName": "My Library", "id": 42, "name": "AI Papers",
				"targets": []any{map[string]any{"id": "C42", "name": "AI Papers", "filesEditable": false}},
			},
			want: nil,
		},
		{
			name: "read-only rejected",
			payload: map[string]any{
				"editable": true, "filesEditable": false,
				"libraryID": 1, "libraryType": "user", "libraryName": "My Library",
			},
			want: nil,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_ = json.NewEncoder(w).Encode(tc.payload)
			}))
			defer srv.Close()

			got, err := NewClient(srv.URL).CurrentTarget()
			if tc.want == nil {
				if err == nil {
					t.Fatalf("expected error, got %+v", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != *tc.want {
				t.Fatalf("got %+v, want %+v", got, *tc.want)
			}
		})
	}
}

func TestPrepareAndImportRoundTripTamperAndPartialRecovery(t *testing.T) {
	pdfPath := makeTempPDF(t, "%PDF-1.7\nhello world\n")
	target := Target{ID: "library:1/collection:7", Name: "My Library / Reading"}

	baseMeta := map[string]any{
		"itemType": "journalArticle",
		"title":    "Deterministic Systems",
		"DOI":      "10.1234/det.2026",
		"url":      "https://example.org/paper",
		"creators": []any{map[string]any{"creatorType": "author", "firstName": "Ada", "lastName": "Lovelace"}},
	}

	outFile := filepath.Join(t.TempDir(), "approved.json")
	prep, err := WritePreparedMetadata(baseMeta, pdfPath, target, outFile)
	if err != nil {
		t.Fatal(err)
	}
	// Refuses to overwrite existing prepared output.
	if _, err := WritePreparedMetadata(baseMeta, pdfPath, target, outFile); err == nil {
		t.Fatalf("expected exclusive-create overwrite refusal")
	}

	// Simulate local Zotero 7 server handling full import + readback.
	var storedItem map[string]any
	var storedAttachment map[string]any
	var failAttachment bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "POST" && r.URL.Path == "/connector/getSelectedCollection":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"editable": true, "filesEditable": true,
				"libraryID": 1, "libraryType": "user", "libraryName": "My Library",
				"collectionID": 7, "collectionName": "Reading",
			})
		case r.Method == "POST" && r.URL.Path == "/connector/saveItems":
			var req struct {
				Items []map[string]any `json:"items"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			storedItem = req.Items[0]
			storedItem["key"] = "ITEM1234"
			w.WriteHeader(http.StatusCreated)
		case r.Method == "POST" && r.URL.Path == "/connector/saveAttachment":
			if failAttachment {
				http.Error(w, "disk full", http.StatusInternalServerError)
				return
			}
			_, _ = io.ReadAll(r.Body)
			var meta map[string]any
			_ = json.Unmarshal([]byte(r.Header.Get("X-Metadata")), &meta)
			storedAttachment = map[string]any{
				"key":         "ATT5678",
				"itemType":    "attachment",
				"contentType": "application/pdf",
				"title":       meta["title"],
				"url":         meta["url"],
			}
			w.WriteHeader(http.StatusCreated)
		case r.Method == "GET" && r.URL.Path == "/api/users/0/items":
			q := r.URL.Query().Get("q")
			if storedItem != nil && strings.Contains(strings.ToLower(storedItem["extra"].(string)), strings.ToLower(q)) {
				_ = json.NewEncoder(w).Encode([]any{map[string]any{"key": "ITEM1234", "data": storedItem}})
				return
			}
			_ = json.NewEncoder(w).Encode([]any{})
		case r.Method == "GET" && r.URL.Path == "/api/users/0/items/ITEM1234/children":
			if storedAttachment != nil {
				_ = json.NewEncoder(w).Encode([]any{map[string]any{"key": "ATT5678", "data": storedAttachment}})
				return
			}
			_ = json.NewEncoder(w).Encode([]any{})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client := NewClient(srv.URL)

	// Tampered metadata must be rejected before any write.
	tampered := make(map[string]any, len(prep.Metadata))
	for k, v := range prep.Metadata {
		tampered[k] = v
	}
	tampered["title"] = "Tampered Title"
	if _, err := client.ImportPDF(tampered, pdfPath); err == nil || !strings.Contains(err.Error(), "Approved metadata changed") {
		t.Fatalf("expected tamper rejection, got %v", err)
	}

	// Happy-path import succeeds and verifies item + attachment.
	loaded, err := LoadMetadata(outFile)
	if err != nil {
		t.Fatal(err)
	}
	res, err := client.ImportPDF(loaded, pdfPath)
	if err != nil {
		t.Fatalf("expected successful import, got %v", err)
	}
	if res["status"] != "imported" || res["item_key"] != "ITEM1234" {
		t.Fatalf("unexpected import result: %+v", res)
	}

	// Reusing the same Import ID must fail closed.
	if _, err := client.ImportPDF(loaded, pdfPath); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("expected reused import ID rejection, got %v", err)
	}

	// Attachment failure produces PartialImportError with recovered item key.
	storedItem = nil
	storedAttachment = nil
	failAttachment = true
	outFile2 := filepath.Join(t.TempDir(), "approved2.json")
	if _, err := WritePreparedMetadata(baseMeta, pdfPath, target, outFile2); err != nil {
		t.Fatal(err)
	}
	loaded2, _ := LoadMetadata(outFile2)
	_, err = client.ImportPDF(loaded2, pdfPath)
	var partial *PartialImportError
	if !errors.As(err, &partial) || partial.MetadataState != "created" || partial.Stage != "attachment" || partial.ItemKey == nil || *partial.ItemKey != "ITEM1234" {
		t.Fatalf("expected PartialImportError with recovered ITEM1234, got %#v", err)
	}
}

func TestReadCommandsResearchPaginationFulltextAndDOIIndex(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/users/0/items":
			if r.URL.Query().Get("itemKey") != "" {
				_ = json.NewEncoder(w).Encode([]any{map[string]any{"key": "P1", "data": map[string]any{"key": "P1", "title": "Paper One"}}})
				return
			}
			// Child match resolves back to parent P1.
			_ = json.NewEncoder(w).Encode([]any{
				map[string]any{"key": "A1", "data": map[string]any{"key": "A1", "itemType": "attachment", "parentItem": "P1"}},
			})
		case "/api/users/0/items/P1":
			_ = json.NewEncoder(w).Encode(map[string]any{"key": "P1", "data": map[string]any{"key": "P1", "itemType": "journalArticle", "title": "Paper One"}})
		case "/api/users/0/items/P1/children":
			_ = json.NewEncoder(w).Encode([]any{
				map[string]any{"key": "A1", "data": map[string]any{"key": "A1", "itemType": "attachment", "contentType": "application/pdf"}},
				map[string]any{"key": "A2", "data": map[string]any{"key": "A2", "itemType": "attachment", "contentType": "application/pdf"}},
			})
		case "/api/users/0/items/A1/fulltext":
			_ = json.NewEncoder(w).Encode(map[string]any{"content": "Indexed text"})
		case "/api/users/0/items/A2/fulltext":
			http.NotFound(w, r)
		case "/api/users/0/items/top":
			_ = json.NewEncoder(w).Encode([]any{
				map[string]any{"key": "P1", "data": map[string]any{"key": "P1", "itemType": "journalArticle", "DOI": "https://doi.org/10.1000/ABC", "extra": "Also 10.1000/DEF"}},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client := NewClient(srv.URL)
	res, err := client.Research("test", 20, 0, true)
	if err != nil {
		t.Fatal(err)
	}
	items := res["items"].([]map[string]any)
	if len(items) != 1 {
		t.Fatalf("expected 1 parent bundle, got %+v", items)
	}
	pdfTexts := items[0]["pdf_texts"].([]map[string]any)
	if len(pdfTexts) != 2 || pdfTexts[0]["status"] != "indexed" || pdfTexts[1]["status"] != "not_indexed" {
		t.Fatalf("unexpected pdf_texts: %+v", pdfTexts)
	}

	idx, err := client.DOIIndex()
	if err != nil {
		t.Fatal(err)
	}
	if len(idx["10.1000/abc"]) != 1 || len(idx["10.1000/def"]) != 1 {
		t.Fatalf("unexpected doiindex: %+v", idx)
	}

	sub, err := client.Subset([]string{"P1", "P1"})
	if err != nil || len(sub) != 1 {
		t.Fatalf("unexpected subset: %+v (%v)", sub, err)
	}
}

func TestPrepareAndImportZotero7RootAndSubcollection(t *testing.T) {
	cases := []struct {
		name      string
		selection map[string]any
		wantID    string
		wantName  string
	}{
		{
			name: "root My Library",
			selection: map[string]any{
				"libraryID": 1, "libraryName": "My Library",
				"libraryEditable": true, "filesEditable": true, "editable": true,
				"id": nil, "name": "My Library",
				"targets": []any{
					map[string]any{"id": "L1", "name": "My Library", "filesEditable": true, "level": 0},
					map[string]any{"id": "C42", "name": "AI Papers", "filesEditable": true, "level": 1},
				},
			},
			wantID:   "L1",
			wantName: "My Library",
		},
		{
			name: "subcollection C42",
			selection: map[string]any{
				"libraryID": 1, "libraryName": "My Library",
				"libraryEditable": true, "filesEditable": true, "editable": true,
				"id": 42, "name": "AI Papers",
				"targets": []any{
					map[string]any{"id": "L1", "name": "My Library", "filesEditable": true, "level": 0},
					map[string]any{"id": "C42", "name": "AI Papers", "filesEditable": true, "level": 1},
				},
			},
			wantID:   "C42",
			wantName: "My Library / AI Papers",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pdfPath := makeTempPDF(t, "%PDF-1.7\nzotero 7 target test\n")
			var storedItem map[string]any
			var storedAttachment map[string]any

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == "POST" && r.URL.Path == "/connector/getSelectedCollection":
					_ = json.NewEncoder(w).Encode(tc.selection)
				case r.Method == "POST" && r.URL.Path == "/connector/saveItems":
					var req struct {
						Items []map[string]any `json:"items"`
					}
					_ = json.NewDecoder(r.Body).Decode(&req)
					storedItem = req.Items[0]
					storedItem["key"] = "Z7ITEM01"
					w.WriteHeader(http.StatusCreated)
				case r.Method == "POST" && r.URL.Path == "/connector/saveAttachment":
					_, _ = io.ReadAll(r.Body)
					var meta map[string]any
					_ = json.Unmarshal([]byte(r.Header.Get("X-Metadata")), &meta)
					storedAttachment = map[string]any{
						"key":         "Z7ATT01",
						"itemType":    "attachment",
						"contentType": "application/pdf",
						"title":       meta["title"],
						"url":         meta["url"],
					}
					w.WriteHeader(http.StatusCreated)
				case r.Method == "GET" && r.URL.Path == "/api/users/0/items":
					q := r.URL.Query().Get("q")
					if storedItem != nil && strings.Contains(strings.ToLower(storedItem["extra"].(string)), strings.ToLower(q)) {
						_ = json.NewEncoder(w).Encode([]any{map[string]any{"key": "Z7ITEM01", "data": storedItem}})
						return
					}
					_ = json.NewEncoder(w).Encode([]any{})
				case r.Method == "GET" && r.URL.Path == "/api/users/0/items/Z7ITEM01/children":
					if storedAttachment != nil {
						_ = json.NewEncoder(w).Encode([]any{map[string]any{"key": "Z7ATT01", "data": storedAttachment}})
						return
					}
					_ = json.NewEncoder(w).Encode([]any{})
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()

			client := NewClient(srv.URL)
			target, err := client.CurrentTarget()
			if err != nil {
				t.Fatalf("CurrentTarget failed: %v", err)
			}
			if target.ID != tc.wantID || target.Name != tc.wantName {
				t.Fatalf("got target %+v, want %s / %s", target, tc.wantID, tc.wantName)
			}

			outFile := filepath.Join(t.TempDir(), "approved.json")
			baseMeta := map[string]any{
				"itemType": "preprint",
				"title":    "Zotero 7 Target Test",
				"url":      "https://example.org/z7",
			}
			if _, err := WritePreparedMetadata(baseMeta, pdfPath, target, outFile); err != nil {
				t.Fatalf("WritePreparedMetadata failed: %v", err)
			}
			loaded, err := LoadMetadata(outFile)
			if err != nil {
				t.Fatalf("LoadMetadata failed: %v", err)
			}
			res, err := client.ImportPDF(loaded, pdfPath)
			if err != nil {
				t.Fatalf("ImportPDF failed: %v", err)
			}
			if res["status"] != "imported" || res["item_key"] != "Z7ITEM01" {
				t.Fatalf("unexpected import result: %+v", res)
			}
		})
	}
}

func TestExtraDOIPunctuationAndDiacriticDuplicateAndDOIOnly(t *testing.T) {
	var seenQueries []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/users/0/items/top":
			_ = json.NewEncoder(w).Encode([]any{
				map[string]any{
					"key": "P1",
					"data": map[string]any{
						"key":      "P1",
						"itemType": "journalArticle",
						"extra":    "See (10.1000/abc). Also 10.1000/def, 10.1000/ghi; 10.1000/jkl: and 10.1002/(SICI)1097-0258(1998).",
					},
				},
			})
		case "/api/users/0/items":
			q := r.URL.Query().Get("q")
			seenQueries = append(seenQueries, q)
			switch q {
			case "10.1000/abc":
				_ = json.NewEncoder(w).Encode([]any{
					map[string]any{
						"key": "P1",
						"data": map[string]any{
							"key":      "P1",
							"itemType": "journalArticle",
							"title":    "Punctuated Extra DOI",
							"extra":    "Ref (10.1000/abc).",
						},
					},
				})
			case "cafe elan study":
				_ = json.NewEncoder(w).Encode([]any{
					map[string]any{
						"key": "P2",
						"data": map[string]any{
							"key":      "P2",
							"itemType": "journalArticle",
							"title":    "Cafe Elan: Study",
						},
					},
				})
			default:
				_ = json.NewEncoder(w).Encode([]any{})
			}
		case "/api/users/0/items/P1/children", "/api/users/0/items/P2/children":
			_ = json.NewEncoder(w).Encode([]any{})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client := NewClient(srv.URL)

	idx, err := client.DOIIndex()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"10.1000/abc", "10.1000/def", "10.1000/ghi", "10.1000/jkl", "10.1002/(sici)1097-0258(1998)"} {
		if len(idx[want]) != 1 || idx[want][0] != "P1" {
			t.Fatalf("expected DOI %q in index, got %+v", want, idx)
		}
	}

	// DOI-only duplicate lookup (empty title) matches stripped extra DOI.
	dup, err := client.FindDuplicate(map[string]any{"DOI": "https://doi.org/10.1000/ABC"})
	if err != nil || dup == nil || dup.Key != "P1" {
		t.Fatalf("expected DOI-only match P1, got %+v (err=%v)", dup, err)
	}

	// Diacritic + smart punctuation fallback retries ASCII-folded NormalizeTitle.
	seenQueries = nil
	dup2, err := client.FindDuplicate(map[string]any{"title": "Café Élan — Study"})
	if err != nil || dup2 == nil || dup2.Key != "P2" {
		t.Fatalf("expected diacritic fallback match P2, got %+v (err=%v, queries=%v)", dup2, err, seenQueries)
	}
	if len(seenQueries) != 2 || seenQueries[1] != "cafe elan study" {
		t.Fatalf("expected fallback query %q, got %v", "cafe elan study", seenQueries)
	}
}

func TestPaginatedChildrenAndPayloadTrimmingAndBatchResearch(t *testing.T) {
	var subsetCalls int
	var singleParentCalls int
	var srvURL string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/users/0/items":
			if ik := r.URL.Query().Get("itemKey"); ik != "" {
				subsetCalls++
				_ = json.NewEncoder(w).Encode([]any{
					map[string]any{
						"key":   "P1",
						"links": map[string]any{"self": map[string]any{"href": "http://example/P1"}},
						"data":  map[string]any{"key": "P1", "itemType": "journalArticle", "title": "Paper 1"},
					},
					map[string]any{
						"key":   "P2",
						"links": map[string]any{"self": map[string]any{"href": "http://example/P2"}},
						"data":  map[string]any{"key": "P2", "itemType": "journalArticle", "title": "Paper 2"},
					},
				})
				return
			}
			_ = json.NewEncoder(w).Encode([]any{
				map[string]any{"key": "A1", "data": map[string]any{"key": "A1", "itemType": "attachment", "parentItem": "P1"}},
				map[string]any{"key": "A2", "data": map[string]any{"key": "A2", "itemType": "attachment", "parentItem": "P2"}},
			})
		case "/api/users/0/items/P1", "/api/users/0/items/P2":
			singleParentCalls++
			http.Error(w, "should batch via subset", http.StatusInternalServerError)
		case "/api/users/0/items/P1/children":
			if r.URL.Query().Get("start") == "100" {
				_ = json.NewEncoder(w).Encode([]any{
					map[string]any{
						"key":   "A1PDF",
						"links": map[string]any{"self": map[string]any{"href": "http://example/A1PDF"}},
						"data":  map[string]any{"key": "A1PDF", "itemType": "attachment", "filename": "paper1.PDF"},
					},
				})
				return
			}
			w.Header().Set("Link", `<`+srvURL+`/api/users/0/items/P1/children?format=json&limit=100&start=100>; rel="next"`)
			_ = json.NewEncoder(w).Encode([]any{
				map[string]any{"key": "N1", "links": map[string]any{"x": 1}, "data": map[string]any{"key": "N1", "itemType": "note"}},
				map[string]any{"key": "AN1", "data": map[string]any{"key": "AN1", "itemType": "annotation"}},
				map[string]any{"key": "HL1", "data": map[string]any{"key": "HL1", "itemType": "highlight"}},
			})
		case "/api/users/0/items/P2/children":
			_ = json.NewEncoder(w).Encode([]any{})
		case "/api/users/0/items/A1PDF/fulltext":
			_ = json.NewEncoder(w).Encode(map[string]any{"content": "PDF page 2 text"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	srvURL = srv.URL

	client := NewClient(srv.URL)

	// HasPDF follows pagination on /children and detects .PDF filename suffix.
	has, err := client.HasPDF("P1")
	if err != nil || !has {
		t.Fatalf("expected paginated HasPDF=true, got %v (err=%v)", has, err)
	}

	// Research batches parent fetches via Subset, trims annotations/highlights & links, and reads fulltext for .PDF suffix.
	res, err := client.Research("batch", 20, 0, true)
	if err != nil {
		t.Fatalf("Research failed: %v", err)
	}
	if subsetCalls != 1 || singleParentCalls != 0 {
		t.Fatalf("expected 1 Subset call and 0 single-parent calls, got subset=%d single=%d", subsetCalls, singleParentCalls)
	}
	items := res["items"].([]map[string]any)
	if len(items) != 2 {
		t.Fatalf("expected 2 items, got %d", len(items))
	}
	p1Item := items[0]["item"].(map[string]any)
	if _, hasLinks := p1Item["links"]; hasLinks {
		t.Fatalf("expected links stripped from parent item: %+v", p1Item)
	}
	children := items[0]["children"].([]any)
	if len(children) != 2 {
		t.Fatalf("expected 2 children (note + attachment, excluding annotation/highlight), got %+v", children)
	}
	for _, ch := range children {
		cm := ch.(map[string]any)
		if _, hasLinks := cm["links"]; hasLinks {
			t.Fatalf("expected links stripped from child: %+v", cm)
		}
	}
	pdfTexts := items[0]["pdf_texts"].([]map[string]any)
	if len(pdfTexts) != 1 || pdfTexts[0]["key"] != "A1PDF" || pdfTexts[0]["status"] != "indexed" {
		t.Fatalf("expected unified PDF detection in ReadBundle fulltext, got %+v", pdfTexts)
	}
}
