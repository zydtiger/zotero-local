package zotero

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

const (
	DefaultBaseURL      = "http://127.0.0.1:23119"
	APIVersion          = "3"
	MaxDuplicateResults = 10000
	ImportIDLabel       = "Zotero Skill Import ID"
	PDFSHA256Label      = "Zotero Skill PDF SHA-256"
	MetadataSHA256Label = "Zotero Skill Metadata SHA-256"
	TargetIDLabel       = "Zotero Skill Target ID"
	TargetNameLabel     = "Zotero Skill Target Name"
	ApprovalSHA256Label = "Zotero Skill Approval SHA-256"
)

var (
	ErrNotFound = errors.New("not found")

	wsRe         = regexp.MustCompile(`\s+`)
	doiPrefixRe  = regexp.MustCompile(`(?i)^https?://(?:dx\.)?doi\.org/`)
	nonAlnumRe   = regexp.MustCompile(`[^a-z0-9]+`)
	extraDOIRe   = regexp.MustCompile(`(?i)10\.\d{4,9}/[-._;()/:A-Z0-9]+`)
	uuidRe       = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	hex64Re      = regexp.MustCompile(`^[0-9a-f]{64}$`)
	linkNextRe   = regexp.MustCompile(`<([^>]+)>\s*;\s*rel="next"`)
	helperLabels = []string{
		ImportIDLabel,
		PDFSHA256Label,
		MetadataSHA256Label,
		TargetIDLabel,
		TargetNameLabel,
		ApprovalSHA256Label,
	}
	nonBibTypes = map[string]bool{
		"attachment": true,
		"note":       true,
		"annotation": true,
	}
	supportedItemFields = map[string]bool{
		"itemType":         true,
		"title":            true,
		"creators":         true,
		"abstractNote":     true,
		"date":             true,
		"DOI":              true,
		"url":              true,
		"repository":       true,
		"archiveID":        true,
		"extra":            true,
		"publicationTitle": true,
		"volume":           true,
		"issue":            true,
		"pages":            true,
		"publisher":        true,
		"place":            true,
		"language":         true,
		"shortTitle":       true,
		"series":           true,
		"seriesTitle":      true,
		"ISBN":             true,
		"ISSN":             true,
		"version":          true,
		"rights":           true,
		"libraryCatalog":   true,
		"accessDate":       true,
	}
)

// PartialImportError signals metadata creation may have occurred while attachment or verification failed.
type PartialImportError struct {
	Stage               string
	Msg                 string
	ImportID            string
	Target              Target
	ItemKey             *string
	MetadataState       string
	AttachmentAttempted bool
}

func (e *PartialImportError) Error() string { return e.Msg }

// Target identifies a local editable Zotero private-library destination.
type Target struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Client talks to Zotero 7's local API and Connector endpoints with proxy bypass.
type Client struct {
	BaseURL    string
	HTTPClient *http.Client
}

// NewClient creates a localhost Zotero client that ignores environment proxy settings.
func NewClient(baseURL string) *Client {
	if baseURL == "" {
		baseURL = DefaultBaseURL
	}
	return &Client{
		BaseURL: strings.TrimRight(baseURL, "/"),
		HTTPClient: &http.Client{
			Timeout:   30 * time.Second,
			Transport: &http.Transport{Proxy: nil},
		},
	}
}

func (c *Client) httpClient(timeout time.Duration) *http.Client {
	if c.HTTPClient != nil {
		cp := *c.HTTPClient
		cp.Timeout = timeout
		return &cp
	}
	return &http.Client{Timeout: timeout, Transport: &http.Transport{Proxy: nil}}
}

// GetJSONWithHeaders sends a GET to Zotero's local API and returns parsed JSON + response headers.
func (c *Client) GetJSONWithHeaders(pathOrURL string) (any, http.Header, error) {
	fullURL := pathOrURL
	if !strings.HasPrefix(pathOrURL, "http://") && !strings.HasPrefix(pathOrURL, "https://") {
		fullURL = c.BaseURL + pathOrURL
	}
	req, err := http.NewRequest("GET", fullURL, nil)
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("Zotero-API-Version", APIVersion)
	resp, err := c.httpClient(15 * time.Second).Do(req)
	if err != nil {
		return nil, nil, errors.New("Zotero local API is unavailable.")
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, nil, errors.New("Zotero local API is unavailable.")
	}
	if resp.StatusCode == http.StatusNotFound {
		return nil, resp.Header, fmt.Errorf("%w: HTTP 404", ErrNotFound)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, resp.Header, fmt.Errorf("Zotero local API request failed (%d).", resp.StatusCode)
	}
	var out any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&out); err != nil {
		return nil, resp.Header, errors.New("Zotero local API returned invalid JSON.")
	}
	return out, resp.Header, nil
}

// GetJSON sends a GET to Zotero's local API and returns parsed JSON.
func (c *Client) GetJSON(path string) (any, error) {
	v, _, err := c.GetJSONWithHeaders(path)
	return v, err
}

// GetAll follows Zotero `Link: rel="next"` pagination and concatenates list pages.
func (c *Client) GetAll(path string) ([]any, error) {
	var all []any
	next := path
	for pages := 0; pages < 1000 && next != ""; pages++ {
		val, hdr, err := c.GetJSONWithHeaders(next)
		if err != nil {
			return nil, err
		}
		list, ok := val.([]any)
		if !ok {
			return nil, errors.New("Zotero local API returned a non-list response.")
		}
		all = append(all, list...)
		next = extractNextLink(hdr.Get("Link"))
	}
	if all == nil {
		all = []any{}
	}
	return all, nil
}

func extractNextLink(linkHeader string) string {
	if linkHeader == "" {
		return ""
	}
	if m := linkNextRe.FindStringSubmatch(linkHeader); m != nil {
		return m[1]
	}
	return ""
}

// PostConnectorJSON posts JSON to Zotero's Connector API.
func (c *Client) PostConnectorJSON(path string, payload any) (int, []byte, error) {
	raw, err := canonicalJSON(payload)
	if err != nil {
		return 0, nil, err
	}
	req, err := http.NewRequest("POST", c.BaseURL+path, bytes.NewReader(raw))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Zotero-Connector-API-Version", APIVersion)
	req.ContentLength = int64(len(raw))
	resp, err := c.httpClient(30 * time.Second).Do(req)
	if err != nil {
		return 0, nil, errors.New("Zotero Connector is unavailable.")
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return 0, nil, errors.New("Zotero Connector is unavailable.")
	}
	return resp.StatusCode, body, nil
}

// PostAttachmentPDF streams a frozen PDF file to /connector/saveAttachment.
func (c *Client) PostAttachmentPDF(frozen *FrozenPDF, meta map[string]any) (int, []byte, error) {
	if _, err := frozen.File.Seek(0, io.SeekStart); err != nil {
		return 0, nil, errors.New("Zotero PDF attachment failed because the local connector or PDF is unavailable.")
	}
	metaBytes, err := json.Marshal(meta)
	if err != nil {
		return 0, nil, err
	}
	req, err := http.NewRequest("POST", c.BaseURL+"/connector/saveAttachment", frozen.File)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/pdf")
	req.Header.Set("X-Zotero-Connector-API-Version", APIVersion)
	req.Header.Set("X-Metadata", escapeNonASCII(string(metaBytes)))
	req.ContentLength = frozen.Size
	resp, err := c.httpClient(120 * time.Second).Do(req)
	if err != nil {
		return 0, nil, errors.New("Zotero PDF attachment failed because the local connector or PDF is unavailable.")
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return 0, nil, errors.New("Zotero PDF attachment failed because the local connector or PDF is unavailable.")
	}
	return resp.StatusCode, body, nil
}

// FrozenPDF holds an immutable unlinked temporary copy of the approved PDF bytes.
type FrozenPDF struct {
	File   *os.File
	Size   int64
	SHA256 string
}

func (f *FrozenPDF) Close() {
	if f != nil && f.File != nil {
		_ = f.File.Close()
	}
}

// FreezePDF copies a verified .pdf file into an unlinked temp file and computes its SHA-256.
func FreezePDF(pdfPath string) (*FrozenPDF, error) {
	info, err := os.Stat(pdfPath)
	if err != nil || info.IsDir() || !strings.EqualFold(filepath.Ext(pdfPath), ".pdf") {
		return nil, errors.New("PDF path must name an existing .pdf file.")
	}
	tmp, err := os.CreateTemp("", "zotero-local-pdf-*")
	if err != nil {
		return nil, errors.New("Cannot create private temporary storage for PDF import.")
	}
	_ = os.Remove(tmp.Name()) // Unlink immediately so bytes stay private and auto-reap on close.

	src, err := os.Open(pdfPath)
	if err != nil {
		_ = tmp.Close()
		return nil, fmt.Errorf("Cannot freeze PDF for import: %s", pdfPath)
	}
	defer src.Close()

	h := sha256.New()
	size, err := io.Copy(io.MultiWriter(tmp, h), src)
	if err != nil {
		_ = tmp.Close()
		return nil, fmt.Errorf("Cannot freeze PDF for import: %s", pdfPath)
	}
	if _, err := tmp.Seek(0, io.SeekStart); err != nil {
		_ = tmp.Close()
		return nil, fmt.Errorf("Cannot freeze PDF for import: %s", pdfPath)
	}
	return &FrozenPDF{File: tmp, Size: size, SHA256: hex.EncodeToString(h.Sum(nil))}, nil
}

// SHA256PDF computes the lowercase hex SHA-256 of an existing .pdf file.
func SHA256PDF(pdfPath string) (string, error) {
	info, err := os.Stat(pdfPath)
	if err != nil || info.IsDir() || !strings.EqualFold(filepath.Ext(pdfPath), ".pdf") {
		return "", errors.New("PDF path must name an existing .pdf file.")
	}
	f, err := os.Open(pdfPath)
	if err != nil {
		return "", fmt.Errorf("Cannot read PDF for SHA-256 verification: %s", pdfPath)
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", fmt.Errorf("Cannot read PDF for SHA-256 verification: %s", pdfPath)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func CleanText(v any) string {
	if v == nil {
		return ""
	}
	return strings.TrimSpace(wsRe.ReplaceAllString(fmt.Sprint(v), " "))
}

func NormalizeDOI(v any) string {
	s := CleanText(v)
	s = doiPrefixRe.ReplaceAllString(s, "")
	return strings.ToLower(strings.Trim(strings.TrimSpace(s), "/"))
}

func NormalizeTitle(v any) string {
	nfkd := norm.NFKD.String(CleanText(v))
	var b strings.Builder
	b.Grow(len(nfkd))
	for _, r := range nfkd {
		if unicode.Is(unicode.Mn, r) {
			continue
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(nonAlnumRe.ReplaceAllString(strings.ToLower(b.String()), " "))
}

func hasNonASCII(s string) bool {
	for _, r := range s {
		if r >= 0x80 {
			return true
		}
	}
	return false
}

func cleanExtractedDOI(m string) string {
	for len(m) > 0 {
		last := m[len(m)-1]
		switch last {
		case '.', ',', ';', ':':
			m = m[:len(m)-1]
		case ')':
			if strings.Count(m, ")") > strings.Count(m, "(") {
				m = m[:len(m)-1]
			} else {
				return m
			}
		default:
			return m
		}
	}
	return m
}

func extractExtraDOIs(extra string) []string {
	matches := extraDOIRe.FindAllString(CleanText(extra), -1)
	if len(matches) == 0 {
		return nil
	}
	out := make([]string, 0, len(matches))
	for _, m := range matches {
		if d := NormalizeDOI(cleanExtractedDOI(m)); d != "" {
			out = append(out, d)
		}
	}
	return out
}

func isPDFAttachment(data map[string]any) bool {
	if CleanText(data["itemType"]) != "attachment" {
		return false
	}
	if strings.EqualFold(CleanText(data["contentType"]), "application/pdf") {
		return true
	}
	for _, field := range []string{"filename", "path", "title"} {
		if strings.HasSuffix(strings.ToLower(CleanText(data[field])), ".pdf") {
			return true
		}
	}
	return false
}

func stripLinks(item map[string]any) map[string]any {
	if item == nil {
		return nil
	}
	if _, hasLinks := item["links"]; !hasLinks {
		return item
	}
	cp := make(map[string]any, len(item)-1)
	for k, v := range item {
		if k == "links" {
			continue
		}
		cp[k] = v
	}
	return cp
}

func itemData(item map[string]any) map[string]any {
	if d, ok := item["data"].(map[string]any); ok {
		return d
	}
	return item
}

func isScalarIdentity(v any) bool {
	switch val := v.(type) {
	case string:
		return strings.TrimSpace(val) != ""
	case json.Number:
		_, err := val.Int64()
		return err == nil
	case int, int64:
		return true
	default:
		return false
	}
}

func isGroupOrFeedTargetID(id string) bool {
	upper := strings.ToUpper(strings.TrimSpace(id))
	return strings.HasPrefix(upper, "G") || strings.HasPrefix(upper, "F")
}

func isPrivateUserLibrary(selection map[string]any) bool {
	if lt, ok := selection["libraryType"]; ok && lt != nil {
		s, isStr := lt.(string)
		if !isStr || (s != "" && !strings.EqualFold(s, "user")) {
			return false
		}
	}
	switch v := selection["libraryID"].(type) {
	case json.Number:
		return v.String() == "1" || v.String() == "0"
	case string:
		s := strings.TrimSpace(v)
		return s == "1" || s == "0"
	case int:
		return v == 1 || v == 0
	case int64:
		return v == 1 || v == 0
	}
	return false
}

// CurrentTarget queries /connector/getSelectedCollection and validates editable private-library identity.
func (c *Client) CurrentTarget() (Target, error) {
	status, raw, err := c.PostConnectorJSON("/connector/getSelectedCollection", map[string]any{})
	if err != nil {
		return Target{}, err
	}
	if status != http.StatusOK {
		return Target{}, fmt.Errorf("Zotero selected-target check failed (%d).", status)
	}
	var selection map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&selection); err != nil || selection == nil {
		return Target{}, errors.New("Zotero selected-target check returned invalid JSON.")
	}
	editable, _ := selection["editable"].(bool)
	filesEditable, _ := selection["filesEditable"].(bool)
	if rawLibEditable, exists := selection["libraryEditable"]; exists {
		if le, ok := rawLibEditable.(bool); !ok || !le {
			return Target{}, errors.New("Select one editable local private-library target in Zotero before an approved import.")
		}
	}
	if !editable || !filesEditable {
		return Target{}, errors.New("Select one editable local private-library target in Zotero before an approved import.")
	}

	libID := selection["libraryID"]
	if !isScalarIdentity(libID) {
		return Target{}, errors.New("Zotero selected target did not include a usable private-library identity.")
	}
	if !isPrivateUserLibrary(selection) {
		return Target{}, errors.New("Zotero selected target is not in the local private user library.")
	}
	libToken := strings.TrimSpace(fmt.Sprint(libID))

	if rawTargets, hasTargets := selection["targets"]; hasTargets {
		targets, targetsOK := rawTargets.([]any)
		if !targetsOK {
			return Target{}, errors.New("Zotero selected target did not match a supported local Connector response shape.")
		}
		rawID := selection["id"]
		rawIDStr := ""
		isRoot := true
		if rawID != nil {
			if !isScalarIdentity(rawID) {
				return Target{}, errors.New("Zotero selected target did not match a supported local Connector response shape.")
			}
			rawIDStr = CleanText(rawID)
			isRoot = rawIDStr == ""
		}

		var candidates []string
		if isRoot {
			candidates = []string{"L" + libToken}
		} else {
			if isGroupOrFeedTargetID(rawIDStr) {
				return Target{}, errors.New("Zotero selected target is not in the local private user library.")
			}
			upperID := strings.ToUpper(rawIDStr)
			if strings.HasPrefix(upperID, "C") || strings.HasPrefix(upperID, "L") {
				candidates = []string{rawIDStr}
			} else {
				candidates = []string{"C" + rawIDStr, rawIDStr}
			}
		}

		var matching []map[string]any
		var resolvedID string
		for _, cand := range targets {
			cm, ok := cand.(map[string]any)
			if !ok || !isScalarIdentity(cm["id"]) {
				return Target{}, errors.New("Zotero selected target did not match a supported local Connector response shape.")
			}
			cid := CleanText(cm["id"])
			for _, want := range candidates {
				if cid == want {
					matching = append(matching, cm)
					resolvedID = cid
					break
				}
			}
		}
		if len(matching) != 1 {
			return Target{}, errors.New("Zotero selected target is not uniquely editable.")
		}
		if isGroupOrFeedTargetID(resolvedID) {
			return Target{}, errors.New("Zotero selected target is not in the local private user library.")
		}
		if fe, _ := matching[0]["filesEditable"].(bool); !fe {
			return Target{}, errors.New("Zotero selected target is not uniquely editable.")
		}

		selName := CleanText(selection["name"])
		libName := CleanText(selection["libraryName"])
		targetEntryName := CleanText(matching[0]["name"])
		var name string
		if isRoot {
			name = CleanText(firstNonNil(firstNonNil(selName, libName), targetEntryName))
		} else {
			colName := CleanText(firstNonNil(selName, targetEntryName))
			if libName != "" && colName != "" && !strings.HasPrefix(strings.ToUpper(resolvedID), "L") {
				name = fmt.Sprintf("%s / %s", libName, colName)
			} else {
				name = colName
			}
		}
		if name == "" {
			return Target{}, errors.New("Zotero selected target did not match a supported local Connector response shape.")
		}
		return Target{ID: resolvedID, Name: name}, nil
	}

	_, hasLibName := selection["libraryName"]
	_, hasColID := selection["collectionID"]
	_, hasColName := selection["collectionName"]
	if hasLibName || hasColID || hasColName {
		rawLibName := selection["libraryName"]
		if !isScalarIdentity(rawLibName) {
			return Target{}, errors.New("Zotero selected target did not include a usable private-library identity.")
		}
		libName := CleanText(rawLibName)
		if hasColID || hasColName {
			rawColID := selection["collectionID"]
			rawColName := selection["collectionName"]
			if !isScalarIdentity(rawColID) || !isScalarIdentity(rawColName) {
				return Target{}, errors.New("Zotero selected collection identity is invalid.")
			}
			return Target{
				ID:   fmt.Sprintf("library:%s/collection:%s", libToken, CleanText(rawColID)),
				Name: fmt.Sprintf("%s / %s", libName, CleanText(rawColName)),
			}, nil
		}
		return Target{ID: "library:" + libToken, Name: libName}, nil
	}

	return Target{}, errors.New("Zotero selected target did not match a supported local Connector response shape.")
}

// HasPDF reports whether itemKey has at least one PDF attachment child.
func (c *Client) HasPDF(itemKey string) (bool, error) {
	children, err := c.GetAll(fmt.Sprintf("/api/users/0/items/%s/children?format=json&limit=100", url.PathEscape(itemKey)))
	if err != nil {
		return false, err
	}
	for _, ch := range children {
		cm, ok := ch.(map[string]any)
		if !ok {
			continue
		}
		if isPDFAttachment(itemData(cm)) {
			return true, nil
		}
	}
	return false, nil
}

// DuplicateMatch represents an existing matching bibliographic item in Zotero.
type DuplicateMatch struct {
	Key    string `json:"key"`
	Title  string `json:"title"`
	HasPDF bool   `json:"has_pdf"`
}

// FindDuplicate searches local Zotero by normalized DOI and exact normalized title.
func (c *Client) FindDuplicate(metadata map[string]any) (*DuplicateMatch, error) {
	doi := NormalizeDOI(metadata["DOI"])
	rawTitle := CleanText(metadata["title"])
	titleNorm := NormalizeTitle(rawTitle)
	if doi == "" && titleNorm == "" {
		return nil, errors.New("Metadata must include a non-empty title or DOI.")
	}
	var needles []string
	seen := map[string]bool{}
	addNeedle := func(n string) {
		if n != "" && !seen[n] {
			seen[n] = true
			needles = append(needles, n)
		}
	}
	addNeedle(doi)
	if titleNorm != "" {
		addNeedle(rawTitle)
		if hasNonASCII(rawTitle) {
			addNeedle(titleNorm)
		}
	}
	for _, needle := range needles {
		exceeded := true
		for start := 0; start < MaxDuplicateResults; start += 100 {
			params := url.Values{}
			params.Set("q", needle)
			params.Set("qmode", "everything")
			params.Set("format", "json")
			params.Set("limit", "100")
			params.Set("start", strconv.Itoa(start))
			raw, err := c.GetJSON("/api/users/0/items?" + params.Encode())
			if err != nil {
				return nil, err
			}
			items, ok := raw.([]any)
			if !ok {
				return nil, errors.New("Zotero duplicate search returned an invalid response.")
			}
			for _, it := range items {
				im, ok := it.(map[string]any)
				if !ok {
					continue
				}
				data := itemData(im)
				if nonBibTypes[CleanText(data["itemType"])] {
					continue
				}
				candDOI := NormalizeDOI(data["DOI"])
				extraDOIs := map[string]bool{}
				for _, d := range extractExtraDOIs(CleanText(data["extra"])) {
					extraDOIs[d] = true
				}
				if (doi != "" && (candDOI == doi || extraDOIs[doi])) || (titleNorm != "" && NormalizeTitle(data["title"]) == titleNorm) {
					key := CleanText(firstNonNil(data["key"], im["key"]))
					has := false
					if key != "" {
						var hErr error
						has, hErr = c.HasPDF(key)
						if hErr != nil {
							return nil, hErr
						}
					}
					return &DuplicateMatch{Key: key, Title: CleanText(data["title"]), HasPDF: has}, nil
				}
			}
			if len(items) < 100 {
				exceeded = false
				break
			}
		}
		if exceeded {
			return nil, fmt.Errorf("Zotero duplicate search exceeded %d items.", MaxDuplicateResults)
		}
	}
	return nil, nil
}

// ValidateMetadata enforces the allowlist of read-back-verifiable bibliographic fields.
func ValidateMetadata(raw map[string]any) (map[string]any, error) {
	if raw == nil {
		return nil, errors.New("Metadata JSON must be an object.")
	}
	var unsupported []string
	for k := range raw {
		if !supportedItemFields[k] {
			unsupported = append(unsupported, k)
		}
	}
	if len(unsupported) > 0 {
		sort.Strings(unsupported)
		return nil, fmt.Errorf("Metadata fields cannot be read back safely: %s", strings.Join(unsupported, ", "))
	}
	normalized := make(map[string]any, len(raw)+1)
	for k, v := range raw {
		normalized[k] = v
	}
	rawType, hasType := normalized["itemType"]
	if !hasType {
		rawType = "preprint"
	}
	typeStr, ok := rawType.(string)
	if !ok || strings.TrimSpace(typeStr) == "" {
		return nil, errors.New("Metadata itemType must be a non-empty string.")
	}
	normalized["itemType"] = CleanText(typeStr)
	if nonBibTypes[strings.ToLower(normalized["itemType"].(string))] {
		return nil, errors.New("Metadata itemType must be a bibliographic Zotero item type.")
	}
	title := CleanText(normalized["title"])
	normalized["title"] = title
	if title == "" {
		return nil, errors.New("Metadata must include non-empty itemType and title.")
	}
	for field, val := range normalized {
		if field == "itemType" || field == "title" {
			continue
		}
		if s, isStr := val.(string); isStr {
			if s == "" {
				return nil, fmt.Errorf("Metadata field '%s' must be non-empty when present.", field)
			}
		} else if field == "creators" {
			rows, isSlice := val.([]any)
			if !isSlice || len(rows) == 0 {
				return nil, errors.New("Metadata creators must be a non-empty list of non-empty objects.")
			}
			for _, row := range rows {
				rm, isMap := row.(map[string]any)
				if !isMap || len(rm) == 0 {
					return nil, errors.New("Metadata creators must be a non-empty list of non-empty objects.")
				}
			}
		} else {
			return nil, fmt.Errorf("Metadata field '%s' must be a string or supported creators list.", field)
		}
	}
	return normalized, nil
}

// ParseMetadataJSON decodes and validates a metadata JSON payload.
func ParseMetadataJSON(raw []byte) (map[string]any, error) {
	var payload map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&payload); err != nil {
		return nil, err
	}
	return ValidateMetadata(payload)
}

// LoadMetadata reads and validates a metadata JSON file (or stdin when path == "-").
func LoadMetadata(path string) (map[string]any, error) {
	var raw []byte
	var err error
	if path == "-" {
		raw, err = io.ReadAll(os.Stdin)
	} else {
		raw, err = os.ReadFile(path)
	}
	if err != nil {
		return nil, fmt.Errorf("Cannot read metadata JSON: %s", path)
	}
	meta, err := ParseMetadataJSON(raw)
	if err != nil {
		return nil, err
	}
	return meta, nil
}

func markerValue(metadata map[string]any, label string) (string, error) {
	extra, ok := metadata["extra"].(string)
	if !ok {
		return "", fmt.Errorf("Metadata extra must contain exactly one '%s' line.", label)
	}
	lowerPrefix := strings.ToLower(label) + ":"
	var lines []string
	for _, line := range strings.Split(strings.ReplaceAll(extra, "\r\n", "\n"), "\n") {
		if strings.HasPrefix(strings.ToLower(line), lowerPrefix) {
			lines = append(lines, line)
		}
	}
	if len(lines) != 1 {
		return "", fmt.Errorf("Metadata extra must contain exactly one '%s' line.", label)
	}
	exactPrefix := label + ": "
	if !strings.HasPrefix(lines[0], exactPrefix) {
		return "", fmt.Errorf("Metadata '%s' line must use an exact label and non-empty value.", label)
	}
	val := lines[0][len(exactPrefix):]
	if val == "" || strings.ContainsAny(val, "\r\n") {
		return "", fmt.Errorf("Metadata '%s' value must be one non-empty line.", label)
	}
	return val, nil
}

func importIDFromMetadata(metadata map[string]any) (string, error) {
	val, err := markerValue(metadata, ImportIDLabel)
	if err != nil {
		return "", err
	}
	if !uuidRe.MatchString(val) {
		return "", errors.New("Zotero Skill Import ID must be a canonical UUID line.")
	}
	return strings.ToLower(val), nil
}

func sha64Marker(metadata map[string]any, label string) (string, error) {
	val, err := markerValue(metadata, label)
	if err != nil {
		return "", err
	}
	if !hex64Re.MatchString(val) {
		return "", fmt.Errorf("%s must be a lowercase 64-hex line.", label)
	}
	return val, nil
}

func metadataWithoutHelperMarkers(metadata map[string]any) map[string]any {
	out := make(map[string]any, len(metadata))
	for k, v := range metadata {
		out[k] = v
	}
	if extra, ok := out["extra"].(string); ok {
		var retained []string
		for _, line := range strings.Split(strings.ReplaceAll(extra, "\r\n", "\n"), "\n") {
			lower := strings.ToLower(line)
			isHelper := false
			for _, label := range helperLabels {
				if strings.HasPrefix(lower, strings.ToLower(label)+":") {
					isHelper = true
					break
				}
			}
			if !isHelper {
				retained = append(retained, line)
			}
		}
		if len(retained) > 0 {
			out["extra"] = strings.Join(retained, "\n")
		} else {
			delete(out, "extra")
		}
	}
	return out
}

func MetadataSHA256(metadata map[string]any) (string, error) {
	raw, err := canonicalJSON(metadataWithoutHelperMarkers(metadata))
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

func ApprovalSHA256(metadata map[string]any, target Target, pdfSHA string) (string, error) {
	payload := map[string]any{
		"metadata":   metadataWithoutHelperMarkers(metadata),
		"pdf_sha256": pdfSHA,
		"target":     map[string]string{"id": target.ID, "name": target.Name},
	}
	raw, err := canonicalJSON(payload)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

// PreparedResult bundles approval-bound metadata and integrity hashes.
type PreparedResult struct {
	Metadata       map[string]any
	ImportID       string
	PDFSHA256      string
	MetadataSHA256 string
	ApprovalSHA256 string
	Target         Target
}

// PrepareMetadata binds metadata to an exact PDF hash and Connector target.
func PrepareMetadata(metadata map[string]any, pdfPath string, target Target) (PreparedResult, error) {
	meta, err := ValidateMetadata(metadata)
	if err != nil {
		return PreparedResult{}, err
	}
	if target.ID == "" || target.Name == "" || strings.ContainsAny(target.ID+target.Name, "\r\n") {
		return PreparedResult{}, errors.New("Target ID and Name must be non-empty single-line values.")
	}
	extra, _ := meta["extra"].(string)
	extraLower := strings.ToLower(extra)
	for _, label := range helperLabels {
		if strings.Contains(extraLower, strings.ToLower(label)) {
			return PreparedResult{}, errors.New("Metadata already contains a Zotero Skill marker line.")
		}
	}
	pdfHash, err := SHA256PDF(pdfPath)
	if err != nil {
		return PreparedResult{}, err
	}
	metaHash, err := MetadataSHA256(meta)
	if err != nil {
		return PreparedResult{}, err
	}
	approvalHash, err := ApprovalSHA256(meta, target, pdfHash)
	if err != nil {
		return PreparedResult{}, err
	}
	importID, err := newUUIDv4()
	if err != nil {
		return PreparedResult{}, err
	}
	prepared := make(map[string]any, len(meta)+1)
	for k, v := range meta {
		prepared[k] = v
	}
	markerBlock := fmt.Sprintf(
		"%s: %s\n%s: %s\n%s: %s\n%s: %s\n%s: %s\n%s: %s",
		ImportIDLabel, importID,
		PDFSHA256Label, pdfHash,
		MetadataSHA256Label, metaHash,
		TargetIDLabel, target.ID,
		TargetNameLabel, target.Name,
		ApprovalSHA256Label, approvalHash,
	)
	trimmedExtra := strings.TrimRight(extra, " \t\r\n")
	if trimmedExtra != "" {
		prepared["extra"] = trimmedExtra + "\n" + markerBlock
	} else {
		prepared["extra"] = markerBlock
	}
	return PreparedResult{
		Metadata:       prepared,
		ImportID:       importID,
		PDFSHA256:      pdfHash,
		MetadataSHA256: metaHash,
		ApprovalSHA256: approvalHash,
		Target:         target,
	}, nil
}

// WritePreparedMetadata writes prepared metadata exclusively (O_EXCL) so existing files are never overwritten.
func WritePreparedMetadata(metadata map[string]any, pdfPath string, target Target, outputPath string) (PreparedResult, error) {
	res, err := PrepareMetadata(metadata, pdfPath, target)
	if err != nil {
		return PreparedResult{}, err
	}
	f, err := os.OpenFile(outputPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return PreparedResult{}, fmt.Errorf("Refusing to overwrite metadata output: %s", outputPath)
		}
		return PreparedResult{}, fmt.Errorf("Cannot write prepared metadata: %s", outputPath)
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(res.Metadata); err != nil {
		_ = f.Close()
		_ = os.Remove(outputPath)
		return PreparedResult{}, fmt.Errorf("Cannot write prepared metadata: %s", outputPath)
	}
	if _, err := f.Write(buf.Bytes()); err != nil {
		_ = f.Close()
		_ = os.Remove(outputPath)
		return PreparedResult{}, fmt.Errorf("Cannot write prepared metadata: %s", outputPath)
	}
	if err := f.Close(); err != nil {
		return PreparedResult{}, fmt.Errorf("Cannot write prepared metadata: %s", outputPath)
	}
	return res, nil
}

func attachmentTitle(importID, pdfSHA string) string {
	return fmt.Sprintf("Zotero Skill PDF — %s — SHA-256 %s", importID, pdfSHA)
}

func (c *Client) findImportMarker(importID string) ([]map[string]any, error) {
	needle := fmt.Sprintf("%s: %s", ImportIDLabel, importID)
	var matches []map[string]any
	for start := 0; start < MaxDuplicateResults; start += 100 {
		params := url.Values{}
		params.Set("q", needle)
		params.Set("qmode", "everything")
		params.Set("format", "json")
		params.Set("limit", "100")
		params.Set("start", strconv.Itoa(start))
		raw, err := c.GetJSON("/api/users/0/items?" + params.Encode())
		if err != nil {
			return nil, err
		}
		items, ok := raw.([]any)
		if !ok {
			return nil, errors.New("Zotero import-marker search returned an invalid response.")
		}
		for _, it := range items {
			im, ok := it.(map[string]any)
			if !ok {
				continue
			}
			data := itemData(im)
			if nonBibTypes[CleanText(data["itemType"])] {
				continue
			}
			candID, err := importIDFromMetadata(data)
			if err == nil && candID == importID {
				matches = append(matches, data)
			}
		}
		if len(items) < 100 {
			return matches, nil
		}
	}
	return nil, fmt.Errorf("Zotero import-marker search exceeded %d items.", MaxDuplicateResults)
}

func (c *Client) recoverItemKey(importID string) *string {
	matches, err := c.findImportMarker(importID)
	if err != nil || len(matches) != 1 {
		return nil
	}
	if key := CleanText(matches[0]["key"]); key != "" {
		return &key
	}
	return nil
}

func metadataSubsetMatches(expected, actual any, field string) bool {
	if field == "DOI" {
		es, eok := expected.(string)
		as, aok := actual.(string)
		if eok && aok {
			return NormalizeDOI(es) == NormalizeDOI(as)
		}
	}
	switch ev := expected.(type) {
	case map[string]any:
		av, ok := actual.(map[string]any)
		if !ok {
			return false
		}
		for k, v := range ev {
			avItem, exists := av[k]
			if !exists || !metadataSubsetMatches(v, avItem, k) {
				return false
			}
		}
		return true
	case []any:
		av, ok := actual.([]any)
		if !ok || len(ev) != len(av) {
			return false
		}
		for i := range ev {
			if !metadataSubsetMatches(ev[i], av[i], "") {
				return false
			}
		}
		return true
	default:
		return fmt.Sprint(expected) == fmt.Sprint(actual)
	}
}

func requireMetadataReadback(expected, actual map[string]any) error {
	for field, val := range expected {
		if field == "id" {
			continue
		}
		actVal, exists := actual[field]
		if !exists || !metadataSubsetMatches(val, actVal, field) {
			return fmt.Errorf("Zotero import verification did not preserve approved metadata field: %s.", field)
		}
	}
	return nil
}

func (c *Client) verifyImport(metadata map[string]any, importID, pdfSHA string) (string, error) {
	matches, err := c.findImportMarker(importID)
	if err != nil {
		return "", err
	}
	if len(matches) != 1 {
		return "", errors.New("Zotero import could not be verified with its exact import ID.")
	}
	data := matches[0]
	itemKey := CleanText(data["key"])
	if itemKey == "" {
		return "", errors.New("Zotero import verification did not return an item key.")
	}
	if err := requireMetadataReadback(metadata, data); err != nil {
		return "", err
	}
	expectedURL, hasURL := metadata["url"].(string)
	children, err := c.GetAll(fmt.Sprintf("/api/users/0/items/%s/children?format=json&limit=100", url.PathEscape(itemKey)))
	if err != nil {
		return "", err
	}
	wantTitle := attachmentTitle(importID, pdfSHA)
	count := 0
	for _, ch := range children {
		cm, ok := ch.(map[string]any)
		if !ok {
			continue
		}
		cd := itemData(cm)
		if CleanText(cd["itemType"]) == "attachment" &&
			strings.ToLower(CleanText(cd["contentType"])) == "application/pdf" &&
			CleanText(cd["title"]) == wantTitle &&
			(!hasURL || CleanText(cd["url"]) == expectedURL) {
			count++
		}
	}
	if count != 1 {
		return "", errors.New("Zotero import could not be verified with its exact PDF attachment binding.")
	}
	return itemKey, nil
}

// ImportPDF creates one new bibliographic item and attaches one verified local PDF.
func (c *Client) ImportPDF(rawMeta map[string]any, pdfPath string) (map[string]any, error) {
	meta, err := ValidateMetadata(rawMeta)
	if err != nil {
		return nil, err
	}
	importID, err := importIDFromMetadata(meta)
	if err != nil {
		return nil, err
	}
	expectedPDFSHA, err := sha64Marker(meta, PDFSHA256Label)
	if err != nil {
		return nil, err
	}
	expectedMetaSHA, err := sha64Marker(meta, MetadataSHA256Label)
	if err != nil {
		return nil, err
	}
	targetID, err := markerValue(meta, TargetIDLabel)
	if err != nil {
		return nil, err
	}
	targetName, err := markerValue(meta, TargetNameLabel)
	if err != nil {
		return nil, err
	}
	target := Target{ID: targetID, Name: targetName}
	expectedApprovalSHA, err := sha64Marker(meta, ApprovalSHA256Label)
	if err != nil {
		return nil, err
	}
	actualMetaSHA, err := MetadataSHA256(meta)
	if err != nil || actualMetaSHA != expectedMetaSHA {
		return nil, errors.New("Approved metadata changed after preparation; prepare metadata again before writing.")
	}
	actualApprovalSHA, err := ApprovalSHA256(meta, target, expectedPDFSHA)
	if err != nil || actualApprovalSHA != expectedApprovalSHA {
		return nil, errors.New("Approved target binding changed after preparation; prepare metadata again before writing.")
	}

	frozen, err := FreezePDF(pdfPath)
	if err != nil {
		return nil, err
	}
	defer frozen.Close()

	if frozen.SHA256 != expectedPDFSHA {
		return nil, errors.New("PDF SHA-256 changed after approval; prepare metadata again before writing.")
	}
	existingMarker, err := c.findImportMarker(importID)
	if err != nil {
		return nil, err
	}
	if len(existingMarker) > 0 {
		return nil, errors.New("Zotero Skill Import ID already exists; prepare fresh metadata before retrying.")
	}
	dup, err := c.FindDuplicate(meta)
	if err != nil {
		return nil, err
	}
	if dup != nil {
		return map[string]any{"status": "duplicate", "item_key": dup.Key, "has_pdf": dup.HasPDF}, nil
	}
	selected, err := c.CurrentTarget()
	if err != nil {
		return nil, err
	}
	if selected.ID != target.ID || selected.Name != target.Name {
		return nil, errors.New("Zotero selected target changed after approval; refusing to write.")
	}

	sessionID := "zotero-skill-" + randomHex16()
	parentID := "zotero-skill-parent-" + randomHex16()
	item := make(map[string]any, len(meta)+1)
	for k, v := range meta {
		item[k] = v
	}
	item["id"] = parentID
	uri, _ := item["url"].(string)

	status, body, err := c.PostConnectorJSON("/connector/saveItems", map[string]any{
		"sessionID": sessionID,
		"uri":       uri,
		"items":     []any{item},
	})
	if err != nil {
		return nil, &PartialImportError{
			Stage:               "metadata",
			Msg:                 err.Error(),
			ImportID:            importID,
			Target:              target,
			ItemKey:             c.recoverItemKey(importID),
			MetadataState:       "unknown",
			AttachmentAttempted: false,
		}
	}
	if status != http.StatusCreated {
		return nil, fmt.Errorf("Zotero metadata creation failed (%d): %s", status, string(body))
	}

	attStatus, attBody, attErr := c.PostAttachmentPDF(frozen, map[string]any{
		"sessionID":    sessionID,
		"parentItemID": parentID,
		"title":        attachmentTitle(importID, expectedPDFSHA),
		"url":          uri,
	})
	if attErr != nil || attStatus != http.StatusCreated {
		msg := ""
		if attErr != nil {
			msg = attErr.Error()
		} else {
			msg = fmt.Sprintf("Zotero PDF attachment failed (%d): %s", attStatus, string(attBody))
		}
		return nil, &PartialImportError{
			Stage:               "attachment",
			Msg:                 msg,
			ImportID:            importID,
			Target:              target,
			ItemKey:             c.recoverItemKey(importID),
			MetadataState:       "created",
			AttachmentAttempted: true,
		}
	}

	itemKey, vErr := c.verifyImport(meta, importID, expectedPDFSHA)
	if vErr != nil {
		return nil, &PartialImportError{
			Stage:               "verification",
			Msg:                 vErr.Error(),
			ImportID:            importID,
			Target:              target,
			ItemKey:             c.recoverItemKey(importID),
			MetadataState:       "created",
			AttachmentAttempted: true,
		}
	}
	return map[string]any{
		"status":     "imported",
		"item_key":   itemKey,
		"import_id":  importID,
		"pdf_sha256": expectedPDFSHA,
		"target":     target,
	}, nil
}

// ReadBundle expands one bibliographic item, its children, and optional indexed PDF text.
func (c *Client) ReadBundle(item map[string]any, fulltext bool) (map[string]any, error) {
	data := itemData(item)
	if parentKey := CleanText(data["parentItem"]); parentKey != "" {
		rawParent, err := c.GetJSON(fmt.Sprintf("/api/users/0/items/%s?format=json", url.PathEscape(parentKey)))
		if err != nil {
			return nil, err
		}
		pm, ok := rawParent.(map[string]any)
		if !ok {
			return nil, errors.New("Zotero item lookup returned invalid JSON.")
		}
		item = pm
		data = itemData(item)
	}
	key := CleanText(firstNonNil(data["key"], item["key"]))
	children, err := c.GetAll(fmt.Sprintf("/api/users/0/items/%s/children?format=json&limit=100", url.PathEscape(key)))
	if err != nil {
		return nil, err
	}
	filteredChildren := make([]any, 0, len(children))
	for _, ch := range children {
		cm, ok := ch.(map[string]any)
		if !ok {
			continue
		}
		childType := strings.ToLower(CleanText(itemData(cm)["itemType"]))
		if childType == "annotation" || childType == "highlight" {
			continue
		}
		filteredChildren = append(filteredChildren, stripLinks(cm))
	}
	texts := []map[string]any{}
	if fulltext {
		for _, ch := range filteredChildren {
			cm, ok := ch.(map[string]any)
			if !ok {
				continue
			}
			att := itemData(cm)
			if !isPDFAttachment(att) {
				continue
			}
			childKey := CleanText(firstNonNil(att["key"], cm["key"]))
			rawFT, ftErr := c.GetJSON(fmt.Sprintf("/api/users/0/items/%s/fulltext?format=json", url.PathEscape(childKey)))
			if errors.Is(ftErr, ErrNotFound) {
				texts = append(texts, map[string]any{"key": childKey, "status": "not_indexed"})
				continue
			}
			if ftErr != nil {
				return nil, ftErr
			}
			ftMap, _ := rawFT.(map[string]any)
			if ftMap == nil {
				ftMap = map[string]any{}
			}
			status := "empty"
			if s, ok := ftMap["content"].(string); ok && s != "" {
				status = "indexed"
			}
			texts = append(texts, map[string]any{"key": childKey, "status": status, "fulltext": ftMap})
		}
	}
	return map[string]any{"item": stripLinks(item), "children": filteredChildren, "pdf_texts": texts}, nil
}

// Research searches one bounded page and resolves matching attachments to unique parent records.
func (c *Client) Research(query string, limit, offset int, fulltext bool) (map[string]any, error) {
	params := url.Values{}
	params.Set("q", query)
	params.Set("qmode", "everything")
	params.Set("format", "json")
	params.Set("limit", strconv.Itoa(limit))
	params.Set("start", strconv.Itoa(offset))
	raw, err := c.GetJSON("/api/users/0/items?" + params.Encode())
	if err != nil {
		return nil, err
	}
	matches, ok := raw.([]any)
	if !ok {
		return nil, errors.New("Zotero search returned a non-list response.")
	}
	parentOrder := []string{}
	seenOrder := map[string]bool{}
	parents := map[string]map[string]any{}
	missingParentKeys := []string{}
	seenMissing := map[string]bool{}
	for _, m := range matches {
		mm, ok := m.(map[string]any)
		if !ok {
			continue
		}
		data := itemData(mm)
		parentKey := CleanText(data["parentItem"])
		key := parentKey
		if key == "" {
			key = CleanText(firstNonNil(data["key"], mm["key"]))
		}
		if key == "" {
			continue
		}
		if parentKey == "" {
			if nonBibTypes[CleanText(data["itemType"])] {
				continue
			}
			if !seenOrder[key] {
				seenOrder[key] = true
				parentOrder = append(parentOrder, key)
			}
			if parents[key] == nil {
				parents[key] = mm
			}
		} else {
			if !seenOrder[parentKey] {
				seenOrder[parentKey] = true
				parentOrder = append(parentOrder, parentKey)
			}
			if parents[parentKey] == nil && !seenMissing[parentKey] {
				seenMissing[parentKey] = true
				missingParentKeys = append(missingParentKeys, parentKey)
			}
		}
	}
	if len(missingParentKeys) > 0 {
		fetched, pErr := c.Subset(missingParentKeys)
		if pErr != nil {
			return nil, pErr
		}
		for _, it := range fetched {
			pm, ok := it.(map[string]any)
			if !ok {
				continue
			}
			pd := itemData(pm)
			if nonBibTypes[CleanText(pd["itemType"])] {
				continue
			}
			pk := CleanText(firstNonNil(pd["key"], pm["key"]))
			if pk != "" && parents[pk] == nil {
				parents[pk] = pm
			}
		}
	}
	bundles := make([]map[string]any, 0, len(parentOrder))
	for _, k := range parentOrder {
		if parents[k] == nil {
			continue
		}
		b, bErr := c.ReadBundle(parents[k], fulltext)
		if bErr != nil {
			return nil, bErr
		}
		bundles = append(bundles, b)
	}
	var nextOffset any
	if len(matches) == limit {
		nextOffset = offset + len(matches)
	}
	return map[string]any{
		"status":          "ok",
		"query":           query,
		"next_offset":     nextOffset,
		"matched_records": len(matches),
		"items":           bundles,
	}, nil
}

// Subset fetches unique item keys in 50-key batches.
func (c *Client) Subset(keys []string) ([]any, error) {
	seen := map[string]bool{}
	unique := make([]string, 0, len(keys))
	for _, k := range keys {
		if k != "" && !seen[k] {
			seen[k] = true
			unique = append(unique, k)
		}
	}
	result := []any{}
	for start := 0; start < len(unique); start += 50 {
		end := start + 50
		if end > len(unique) {
			end = len(unique)
		}
		params := url.Values{}
		params.Set("itemKey", strings.Join(unique[start:end], ","))
		params.Set("format", "json")
		params.Set("limit", "100")
		raw, err := c.GetJSON("/api/users/0/items?" + params.Encode())
		if err != nil {
			return nil, err
		}
		batch, ok := raw.([]any)
		if !ok {
			return nil, errors.New("Zotero subset lookup returned a non-list response.")
		}
		result = append(result, batch...)
	}
	return result, nil
}

// DOIIndex maps every normalized DOI in top-level bibliographic items and Extra to item keys.
func (c *Client) DOIIndex() (map[string][]string, error) {
	items, err := c.GetAll("/api/users/0/items/top?format=json&limit=100")
	if err != nil {
		return nil, err
	}
	out := map[string][]string{}
	for _, it := range items {
		im, ok := it.(map[string]any)
		if !ok {
			continue
		}
		data := itemData(im)
		if nonBibTypes[CleanText(data["itemType"])] {
			continue
		}
		key := CleanText(firstNonNil(data["key"], im["key"]))
		seen := map[string]bool{}
		if d := NormalizeDOI(data["DOI"]); d != "" {
			seen[d] = true
		}
		for _, d := range extractExtraDOIs(CleanText(data["extra"])) {
			seen[d] = true
		}
		for d := range seen {
			out[d] = append(out[d], key)
		}
	}
	return out, nil
}

func canonicalJSON(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

func escapeNonASCII(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r < 0x80 {
			b.WriteRune(r)
		} else if r <= 0xFFFF {
			fmt.Fprintf(&b, `\u%04x`, r)
		} else {
			r1 := 0xD800 + ((r - 0x10000) >> 10)
			r2 := 0xDC00 + ((r - 0x10000) & 0x3FF)
			fmt.Fprintf(&b, `\u%04x\u%04x`, r1, r2)
		}
	}
	return b.String()
}

func newUUIDv4() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}

func randomHex16() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func firstNonNil(a, b any) any {
	if a != nil && fmt.Sprint(a) != "" {
		return a
	}
	return b
}
