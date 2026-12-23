package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"

	"github.com/zydtiger/zotero-local/internal/zotero"
)

func main() {
	if len(os.Args) < 2 {
		printUsage(os.Stderr)
		os.Exit(2)
	}
	cmd := os.Args[1]
	args := os.Args[2:]
	if cmd == "-h" || cmd == "--help" || cmd == "help" {
		printUsage(os.Stderr)
		os.Exit(0)
	}

	client := zotero.NewClient(os.Getenv("ZOTERO_LOCAL_URL"))
	payload, err := dispatch(client, cmd, args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printUsage(os.Stderr)
			os.Exit(0)
		}
		var partial *zotero.PartialImportError
		if errors.As(err, &partial) {
			status := "uncertain"
			var metaCreated any
			if partial.MetadataState == "created" {
				status = "partial"
				metaCreated = true
			}
			printJSON(os.Stderr, map[string]any{
				"status":               status,
				"metadata_state":       partial.MetadataState,
				"metadata_created":     metaCreated,
				"attachment_attempted": partial.AttachmentAttempted,
				"attachment_verified":  false,
				"stage":                partial.Stage,
				"error":                partial.Msg,
				"import_id":            partial.ImportID,
				"target":               partial.Target,
				"item_key":             partial.ItemKey,
				"recovery":             "Do not retry or delete blindly; inspect this exact import ID and target in Zotero.",
			})
			os.Exit(3)
		}
		printJSON(os.Stderr, map[string]any{"status": "error", "error": err.Error()})
		os.Exit(2)
	}
	printJSON(os.Stdout, payload)
}

func printUsage(w io.Writer) {
	fmt.Fprintf(w, `Usage:
  zotero-local research (-q|--query) QUERY [--limit N] [--offset N] [--fulltext]
  zotero-local inspect [--fulltext] KEY
  zotero-local item KEY
  zotero-local children KEY
  zotero-local fulltext ATTACHMENT_KEY
  zotero-local subset KEY [KEY ...]
  zotero-local collections | tags | doiindex | itemtypes
  zotero-local duplicate [--title TITLE] [--doi DOI]
  zotero-local target
  zotero-local prepare --metadata FILE|- --pdf PDF --output FILE [--check-duplicate]
  zotero-local import --metadata FILE --pdf PDF
`)
}

type boolFlagger interface {
	IsBoolFlag() bool
}

// permuteFlags moves flag arguments before positional arguments (stopping at "--")
// so Go's flag.FlagSet accepts trailing flags after positional arguments.
func permuteFlags(fs *flag.FlagSet, args []string) []string {
	var flags []string
	var positionals []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			positionals = append(positionals, args[i:]...)
			break
		}
		if strings.HasPrefix(arg, "-") && arg != "-" {
			flags = append(flags, arg)
			name := strings.TrimLeft(arg, "-")
			if !strings.Contains(name, "=") {
				if f := fs.Lookup(name); f != nil {
					isBool := false
					if bf, ok := f.Value.(boolFlagger); ok && bf.IsBoolFlag() {
						isBool = true
					}
					if !isBool && i+1 < len(args) {
						i++
						flags = append(flags, args[i])
					}
				}
			}
			continue
		}
		positionals = append(positionals, arg)
	}
	return append(flags, positionals...)
}

func newFlagSet(cmd string) *flag.FlagSet {
	fs := flag.NewFlagSet("zotero-local "+cmd, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	return fs
}

func parseNoArgs(cmd string, args []string) error {
	fs := newFlagSet(cmd)
	if err := fs.Parse(permuteFlags(fs, args)); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("%s does not accept positional arguments", cmd)
	}
	return nil
}

func parsePositionalArgs(cmd string, args []string) ([]string, error) {
	fs := newFlagSet(cmd)
	if err := fs.Parse(permuteFlags(fs, args)); err != nil {
		return nil, err
	}
	return fs.Args(), nil
}

func dispatch(c *zotero.Client, cmd string, args []string) (any, error) {
	switch cmd {
	case "research":
		fs := newFlagSet("research")
		var query string
		fs.StringVar(&query, "query", "", "search query")
		fs.StringVar(&query, "q", "", "search query")
		limit := fs.Int("limit", 20, "max records (1..100)")
		offset := fs.Int("offset", 0, "pagination offset")
		fulltext := fs.Bool("fulltext", false, "include indexed PDF text")
		if err := fs.Parse(permuteFlags(fs, args)); err != nil {
			return nil, err
		}
		if fs.NArg() != 0 {
			return nil, errors.New("research does not accept positional arguments")
		}
		if query == "" {
			return nil, errors.New("research requires --query/-q")
		}
		if *limit < 1 || *limit > 100 {
			return nil, errors.New("limit must be between 1 and 100")
		}
		if *offset < 0 {
			return nil, errors.New("offset must be nonnegative")
		}
		return c.Research(query, *limit, *offset, *fulltext)

	case "inspect":
		fs := newFlagSet("inspect")
		fulltext := fs.Bool("fulltext", false, "include indexed PDF text")
		if err := fs.Parse(permuteFlags(fs, args)); err != nil {
			return nil, err
		}
		if fs.NArg() != 1 {
			return nil, errors.New("inspect requires one item KEY")
		}
		key := fs.Arg(0)
		raw, err := c.GetJSON(fmt.Sprintf("/api/users/0/items/%s?format=json", url.PathEscape(key)))
		if err != nil {
			return nil, err
		}
		im, ok := raw.(map[string]any)
		if !ok {
			return nil, errors.New("Zotero item lookup returned invalid JSON.")
		}
		bundle, err := c.ReadBundle(im, *fulltext)
		if err != nil {
			return nil, err
		}
		bundle["status"] = "ok"
		return bundle, nil

	case "item":
		pos, err := parsePositionalArgs("item", args)
		if err != nil {
			return nil, err
		}
		if len(pos) != 1 {
			return nil, errors.New("item requires one item KEY")
		}
		res, err := c.GetJSON(fmt.Sprintf("/api/users/0/items/%s?format=json", url.PathEscape(pos[0])))
		if err != nil {
			return nil, err
		}
		return map[string]any{"status": "ok", "result": res}, nil

	case "children":
		pos, err := parsePositionalArgs("children", args)
		if err != nil {
			return nil, err
		}
		if len(pos) != 1 {
			return nil, errors.New("children requires one item KEY")
		}
		res, err := c.GetAll(fmt.Sprintf("/api/users/0/items/%s/children?format=json&limit=100", url.PathEscape(pos[0])))
		if err != nil {
			return nil, err
		}
		return map[string]any{"status": "ok", "result": res}, nil

	case "fulltext":
		pos, err := parsePositionalArgs("fulltext", args)
		if err != nil {
			return nil, err
		}
		if len(pos) != 1 {
			return nil, errors.New("fulltext requires one attachment KEY")
		}
		res, err := c.GetJSON(fmt.Sprintf("/api/users/0/items/%s/fulltext?format=json", url.PathEscape(pos[0])))
		if err != nil {
			return nil, err
		}
		return map[string]any{"status": "ok", "result": res}, nil

	case "subset":
		pos, err := parsePositionalArgs("subset", args)
		if err != nil {
			return nil, err
		}
		if len(pos) == 0 {
			return nil, errors.New("subset requires one or more item KEYs")
		}
		res, err := c.Subset(pos)
		if err != nil {
			return nil, err
		}
		return map[string]any{"status": "ok", "result": res}, nil

	case "collections":
		if err := parseNoArgs("collections", args); err != nil {
			return nil, err
		}
		res, err := c.GetAll("/api/users/0/collections?format=json&limit=100")
		if err != nil {
			return nil, err
		}
		return map[string]any{"status": "ok", "result": res}, nil

	case "tags":
		if err := parseNoArgs("tags", args); err != nil {
			return nil, err
		}
		res, err := c.GetAll("/api/users/0/tags?format=json&limit=100")
		if err != nil {
			return nil, err
		}
		return map[string]any{"status": "ok", "result": res}, nil

	case "itemtypes":
		if err := parseNoArgs("itemtypes", args); err != nil {
			return nil, err
		}
		res, err := c.GetJSON("/api/itemTypes")
		if err != nil {
			return nil, err
		}
		return map[string]any{"status": "ok", "result": res}, nil

	case "doiindex":
		if err := parseNoArgs("doiindex", args); err != nil {
			return nil, err
		}
		res, err := c.DOIIndex()
		if err != nil {
			return nil, err
		}
		return map[string]any{"status": "ok", "result": res}, nil

	case "target":
		if err := parseNoArgs("target", args); err != nil {
			return nil, err
		}
		target, err := c.CurrentTarget()
		if err != nil {
			return nil, err
		}
		return map[string]any{"status": "ready", "target": target}, nil

	case "duplicate":
		fs := newFlagSet("duplicate")
		title := fs.String("title", "", "paper title")
		doi := fs.String("doi", "", "optional DOI")
		if err := fs.Parse(permuteFlags(fs, args)); err != nil {
			return nil, err
		}
		if fs.NArg() != 0 {
			return nil, errors.New("duplicate does not accept positional arguments")
		}
		if strings.TrimSpace(*title) == "" && strings.TrimSpace(*doi) == "" {
			return nil, errors.New("duplicate requires --title or --doi")
		}
		match, err := c.FindDuplicate(map[string]any{"title": *title, "DOI": *doi})
		if err != nil {
			return nil, err
		}
		status := "not_found"
		if match != nil {
			status = "duplicate"
		}
		return map[string]any{"status": status, "match": match}, nil

	case "prepare":
		fs := newFlagSet("prepare")
		metaPath := fs.String("metadata", "", "base metadata JSON file (or - for stdin)")
		pdfPath := fs.String("pdf", "", "verified local .pdf path")
		outPath := fs.String("output", "", "output file for approval-bound metadata")
		checkDup := fs.Bool("check-duplicate", false, "check DOI/title duplicates before writing output")
		if err := fs.Parse(permuteFlags(fs, args)); err != nil {
			return nil, err
		}
		if fs.NArg() != 0 {
			return nil, errors.New("prepare does not accept positional arguments")
		}
		if *metaPath == "" || *pdfPath == "" || *outPath == "" {
			return nil, errors.New("prepare requires --metadata, --pdf, and --output")
		}
		meta, err := zotero.LoadMetadata(*metaPath)
		if err != nil {
			return nil, err
		}
		if *checkDup {
			match, err := c.FindDuplicate(meta)
			if err != nil {
				return nil, err
			}
			if match != nil {
				return map[string]any{"status": "duplicate", "match": match}, nil
			}
		}
		target, err := c.CurrentTarget()
		if err != nil {
			return nil, err
		}
		prep, err := zotero.WritePreparedMetadata(meta, *pdfPath, target, *outPath)
		if err != nil {
			return nil, err
		}
		return map[string]any{
			"status":          "prepared",
			"import_id":       prep.ImportID,
			"pdf_sha256":      prep.PDFSHA256,
			"metadata_sha256": prep.MetadataSHA256,
			"approval_sha256": prep.ApprovalSHA256,
			"target":          prep.Target,
			"metadata":        prep.Metadata,
		}, nil

	case "import":
		fs := newFlagSet("import")
		metaPath := fs.String("metadata", "", "approved metadata JSON file")
		pdfPath := fs.String("pdf", "", "verified local .pdf path")
		if err := fs.Parse(permuteFlags(fs, args)); err != nil {
			return nil, err
		}
		if fs.NArg() != 0 {
			return nil, errors.New("import does not accept positional arguments")
		}
		if *metaPath == "" || *pdfPath == "" {
			return nil, errors.New("import requires --metadata and --pdf")
		}
		meta, err := zotero.LoadMetadata(*metaPath)
		if err != nil {
			return nil, err
		}
		return c.ImportPDF(meta, *pdfPath)

	default:
		return nil, fmt.Errorf("Unsupported command: %s", cmd)
	}
}

func printJSON(w *os.File, v any) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
	_, _ = w.Write(buf.Bytes())
}
