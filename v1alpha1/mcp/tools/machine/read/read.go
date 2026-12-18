// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

// Package read is the read tool: a file or a directory on this machine, a page at a time.
package read

import (
	"bytes"
	"cmp"
	"context"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tool"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tools/machine/shell"
	"github.com/tunneld-it/tunneld/v1alpha1/util/cacheutil"
	"golang.org/x/text/unicode/norm"
)

// Tool is read.
var Tool = tool.New(sdk.Tool{
	Name:        "read",
	Title:       "Read a file",
	Description: "Read the contents of a file or directory. Supports text files, images, and PDFs. Each text line is prefixed by its 1-based line number as <line>: <content>. The prefix is for reference and is not part of the file content. Directory entries are returned one per line. Use offset and limit to read large files or directories in sections. Prefer one larger read over many small slices, and use grep to find specific content in large files.",
	// Reads, and changes nothing.
	Annotations: &sdk.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: new(false)},
}, run, tool.Attributes[In, Out]{})

// In is what read takes.
type In struct {
	Path   string `json:"path" jsonschema:"File or directory to read"`
	Offset *int   `json:"offset,omitempty" jsonschema:"The line or directory entry to start reading from (1-based)"`
	Limit  *int   `json:"limit,omitempty" jsonschema:"The maximum number of lines or directory entries to read (defaults to and capped at 2000)"`
}

// Out is what read answers, OpenCode's TextContent, DirectoryContent and
// MediaContent as one, told apart by Type: a page of a text file, a page of a
// directory's entries, or media, any file not text.
type Out struct {
	Type    string   `json:"type,omitempty" jsonschema:"text, directory or media"`
	Offset  int      `json:"offset,omitempty"`
	Next    *int     `json:"next,omitempty" jsonschema:"The line, or for a directory the entry, to continue reading from. Absent when the content reaches the end of the file, or the listing its last entry."`
	Content string   `json:"content,omitempty"`
	Entries []string `json:"entries,omitempty"`
	Mime    string   `json:"mime,omitempty"`
	Name    string   `json:"name,omitempty"`
	URI     string   `json:"uri,omitempty"`
}

// The limits on what one read returns, OpenCode's: a page's lines and
// bytes, the characters shown of a line too long for a page, the lines an
// offset past the end shows from the end, and the largest media taken in.
const (
	maxReadLines   = 2000
	maxReadBytes   = 50 * 1024
	excerptChars   = 2000
	tailLines      = 100
	maxMediaBytes  = 20 * 1024 * 1024
	mediaKeptFor   = 10 * time.Minute
	readFolderName = "read"
)

// run reads in.Path as a person at the agent shell would, through shell:
// the page of a text file, a directory's listing, or any other file copied into a
// snapshot in read's cache folder, the screen showing a page's size, the
// listing, or the file's type and size;
// tunneld then answers from the snapshot as OpenCode's read answers. Media is
// answered as itself and by a URL on the tunnel signed for ten minutes; its
// snapshot is kept that long, any other removed once answered.
func run(c tool.Context, ctx context.Context, req *sdk.CallToolRequest, in In) (*sdk.CallToolResult, Out, error) {
	start := time.Now()
	var out Out
	refuse := func(text string) (*sdk.CallToolResult, Out, error) {
		c.Logged(ctx, "read", "refused", start)
		return &sdk.CallToolResult{IsError: true, Content: []sdk.Content{&sdk.TextContent{Text: text}}}, out, nil
	}
	if strings.ContainsRune(in.Path, 0) {
		return refuse("the path has a NUL byte, which a shell cannot carry")
	}
	path, err := filepath.Abs(in.Path)
	if err != nil {
		return refuse(err.Error())
	}
	requested := 1
	if in.Offset != nil && *in.Offset != 0 {
		requested = *in.Offset
	}
	limit := maxReadLines
	if in.Limit != nil && *in.Limit > 0 {
		limit = min(*in.Limit, maxReadLines)
	}

	// What the path is, which says what the shell is to run.
	info, err := os.Stat(path)
	switch {
	case os.IsNotExist(err):
		return refuse(missing(in.Path, path))
	case err != nil:
		return refuse("Unable to read " + in.Path + ": " + err.Error())
	case info.IsDir() && requested < 0:
		return refuse("A negative offset only works for files, and " + in.Path + " is a directory")
	case !info.IsDir() && !info.Mode().IsRegular():
		return refuse("Path is not a file or directory: " + in.Path)
	}
	var media string
	if info.Mode().IsRegular() {
		file, err := os.Open(path)
		if err != nil {
			return refuse("Unable to read " + in.Path + ": " + err.Error())
		}
		// Typed by its first bytes as a browser types them: anything not
		// text is media.
		head := make([]byte, 512)
		n, _ := io.ReadFull(file, head)
		_ = file.Close()
		if base, _, _ := strings.Cut(http.DetectContentType(head[:n]), ";"); !strings.HasPrefix(base, "text/") {
			media = base
		}
		if media != "" && info.Size() > maxMediaBytes {
			return refuse("Media exceeds " + strconv.Itoa(maxMediaBytes) + " byte ingestion limit: " + in.Path)
		}
	}

	cacheDir := cacheutil.Dir()
	if cacheDir == "" {
		return refuse("read: this machine has no cache directory to keep what it reads in")
	}
	outputDir := filepath.Join(cacheDir, readFolderName)
	if err := os.MkdirAll(outputDir, 0o700); err != nil {
		return refuse(err.Error())
	}
	sweep(outputDir, start)
	outputFile, err := os.CreateTemp(outputDir, "*.out")
	if err != nil {
		return refuse(err.Error())
	}
	_ = outputFile.Close()
	shellID := strings.TrimSuffix(filepath.Base(outputFile.Name()), ".out")

	// The command: the page, the listing or the file into the snapshot, then
	// on the screen how much of the page, the listing itself, or the file's
	// type and size. A page is read a line past its limit, so the line
	// after it is known to be there; one before the file's start, or past
	// its end, is the file's last lines.
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
	snapshot := filepath.Join(outputDir, shellID+".txt")
	from, total := requested, 0
	var command string
	switch {
	case info.IsDir():
		command = "ls -1Ap " + quote(path) + " > " + quote(snapshot) + " && cat " + quote(snapshot)
	case media != "":
		snapshot = filepath.Join(outputDir, shellID+extension(path))
		command = "cp " + quote(path) + " " + quote(snapshot) + " && printf '%s, %d bytes\\n' " + quote(media) + " $(wc -c < " + quote(snapshot) + ")"
	default:
		total, err = lineCount(path)
		if err != nil {
			return refuse("Unable to read " + in.Path + ": " + err.Error())
		}
		switch {
		case requested < 0:
			from = max(1, total+1+requested)
		case requested > total:
			from = max(1, total+1-min(limit, tailLines))
		}
		command = "sed -n '" + strconv.Itoa(from) + "," + strconv.Itoa(from+limit) + "p' " + quote(path) + " > " + quote(snapshot) + " && printf '%d lines, %d bytes\\n' $(wc -l < " + quote(snapshot) + ") $(wc -c < " + quote(snapshot) + ")"
	}
	params := *req.Params
	params.Meta = maps.Clone(params.Meta)
	if params.Meta == nil {
		params.Meta = sdk.Meta{}
	}
	params.Meta[shell.ShellIDMetaKey] = shellID
	shellRequest := *req
	shellRequest.Params = &params
	result, ran, err := shell.Run(c, ctx, &shellRequest, shell.In{Command: command})
	if err != nil || result.IsError {
		_ = os.Remove(snapshot)
		c.Logged(ctx, "read", "refused", start)
		return result, out, err
	}
	if ran.ExitCode == nil || *ran.ExitCode != 0 {
		_ = os.Remove(snapshot)
		return refuse(ran.Output)
	}
	read, err := os.ReadFile(snapshot)
	if media == "" {
		_ = os.Remove(snapshot)
	}
	if err != nil {
		return refuse("Unable to read " + in.Path + ": " + err.Error())
	}

	var content []sdk.Content
	switch {
	case info.IsDir():
		out, content = directory(in.Path, requested, limit, read)
		// Its uri is the directory as a gzipped tarball, a zip on Windows,
		// made when it is fetched, from a .dir naming it: kept, as media's
		// snapshot is, for its URL.
		archive := ".tar.gz"
		if runtime.GOOS == "windows" {
			archive = ".zip"
		}
		if os.WriteFile(filepath.Join(outputDir, shellID+".dir"), []byte(path), 0o600) == nil {
			out.URI = c.FileURL(filepath.Join(outputDir, shellID+archive))
		}
	case media != "":
		out = Out{Type: "media", Mime: media, Name: filepath.Base(path), URI: c.FileURL(snapshot)}
		if out.URI == "" {
			out.URI = (&url.URL{Scheme: "file", Path: path}).String()
		}
		// The model is given what it can take: an image it reads as one, as
		// an image; audio as audio; a PDF whole; anything else by its URL
		// alone, its bytes no use in a model's context.
		kind, _, _ := strings.Cut(media, "/")
		switch {
		case slices.Contains(modelImages, media):
			content = []sdk.Content{&sdk.TextContent{Text: "Image read successfully"}, &sdk.ImageContent{Data: read, MIMEType: media}}
		case kind == "audio":
			content = []sdk.Content{&sdk.TextContent{Text: "Audio read successfully"}, &sdk.AudioContent{Data: read, MIMEType: media}}
		case media == "application/pdf":
			content = []sdk.Content{&sdk.TextContent{Text: "PDF read successfully"}, &sdk.EmbeddedResource{Resource: &sdk.ResourceContents{URI: out.URI, MIMEType: media, Blob: read}}}
		default:
			said := map[string]string{"image": "Image", "video": "Video"}[kind]
			if said == "" {
				said = "File"
			}
			size := int64(len(read))
			content = []sdk.Content{&sdk.TextContent{Text: said + " read successfully"}, &sdk.ResourceLink{URI: out.URI, Name: out.Name, MIMEType: media, Size: &size}}
		}
	default:
		if bytes.IndexByte(read, 0) >= 0 {
			return refuse("Cannot read binary file: " + in.Path)
		}
		out, content = page(in.Path, requested, from, total, limit, read)
	}
	c.Logged(ctx, "read", "read", start)
	return &sdk.CallToolResult{Content: content}, out, nil
}

// directory is a page of a directory's listing, ls -1Ap's: folders first,
// marked /, then names in order, from the entry offset names, and what the
// model reads of it.
func directory(path string, offset, limit int, listed []byte) (Out, []sdk.Content) {
	entries := slices.DeleteFunc(strings.Split(string(listed), "\n"), func(entry string) bool { return entry == "" })
	slices.SortStableFunc(entries, func(a, b string) int {
		if folders := strings.HasSuffix(b, "/"); strings.HasSuffix(a, "/") != folders {
			if folders {
				return 1
			}
			return -1
		}
		return cmp.Or(strings.Compare(strings.ToLower(a), strings.ToLower(b)), strings.Compare(a, b))
	})
	first := max(offset, 1)
	selected := entries[min(first-1, len(entries)):min(first-1+limit, len(entries))]
	out := Out{Type: "directory", Entries: selected}
	text := []string{"Read directory " + path + ", 0 entries"}
	if len(selected) > 0 {
		text = []string{"Read directory " + path + ", entries " + strconv.Itoa(first) + "-" + strconv.Itoa(first+len(selected)-1)}
	}
	text = append(text, selected...)
	if first-1+len(selected) < len(entries) {
		next := first + len(selected)
		out.Next = &next
		text = append(text, "[Output truncated. Continue reading with offset: "+strconv.Itoa(next)+"]")
	}
	return out, []sdk.Content{&sdk.TextContent{Text: strings.Join(text, "\n")}}
}

// page is a page of a text file from line from, as OpenCode's: its lines,
// each without the \r of a CRLF, the file's byte-order mark dropped; ending
// at limit lines or maxReadBytes, a line too long for any page shown as its
// first excerptChars characters when it starts the page; and what the model
// reads of it, numbered. requested and total say whether the page is the
// file's last lines, for an offset past its end.
func page(path string, requested, from, total, limit int, read []byte) (Out, []sdk.Content) {
	text := string(read)
	if from == 1 {
		text = strings.TrimPrefix(text, "\ufeff")
	}
	lines := strings.Split(text, "\n")
	if strings.HasSuffix(text, "\n") || text == "" {
		lines = lines[:len(lines)-1]
	}
	var entries []string
	var next *int
	size := 0
	var oversized struct {
		line, bytes int
		excerpt     string
	}
	for i, line := range lines {
		number := from + i
		line = strings.TrimSuffix(line, "\r")
		if len(entries) >= limit {
			next = &number
			break
		}
		if len(line) > maxReadBytes {
			if len(entries) > 0 {
				next = &number
				break
			}
			oversized.line, oversized.bytes = number, len(line)
			if runes := []rune(line); len(runes) > excerptChars {
				line = string(runes[:excerptChars])
			}
			oversized.excerpt = line
			if i+1 < len(lines) {
				after := number + 1
				next = &after
			}
			break
		}
		cost := len(line)
		if len(entries) > 0 {
			cost++
		}
		if len(entries) > 0 && size+cost > maxReadBytes {
			next = &number
			break
		}
		entries = append(entries, line)
		size += cost
	}
	out := Out{Type: "text", Offset: from, Content: strings.Join(entries, "\n"), Next: next}
	var model []string
	pastEnd := ""
	if requested > total && requested > 1 {
		pastEnd = " (offset " + strconv.Itoa(requested) + " is past the end; the file has " + strconv.Itoa(total) + " " + plural(total, "line", "lines") + ")"
	}
	switch {
	case oversized.line > 0:
		out.Offset, out.Content = oversized.line, ""
		model = []string{
			"Read file " + path + ", line " + strconv.Itoa(oversized.line) + pastEnd,
			strconv.Itoa(oversized.line) + ": [line " + strconv.Itoa(oversized.line) + " is " + sized(oversized.bytes) + "; only its first " + thousands(excerptChars) + " characters are shown below]",
			oversized.excerpt,
		}
	case len(entries) == 0:
		model = []string{"Read file " + path + ", 0 lines" + pastEnd}
	default:
		model = []string{"Read file " + path + ", lines " + strconv.Itoa(from) + "-" + strconv.Itoa(from+len(entries)-1) + pastEnd}
		for i, line := range entries {
			model = append(model, strconv.Itoa(from+i)+": "+line)
		}
	}
	if next != nil {
		model = append(model, "[Output truncated. Continue reading with offset: "+strconv.Itoa(*next)+"]")
	}
	return out, []sdk.Content{&sdk.TextContent{Text: strings.Join(model, "\n")}}
}

// lineCount is how many lines the file at path has: each \n ends one, and
// text after the last is one more.
func lineCount(path string) (int, error) {
	file, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer func() { _ = file.Close() }()
	count, last := 0, byte('\n')
	buffer := make([]byte, 64*1024)
	for {
		n, err := file.Read(buffer)
		count += bytes.Count(buffer[:n], []byte{'\n'})
		if n > 0 {
			last = buffer[n-1]
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return 0, err
		}
	}
	if last != '\n' {
		count++
	}
	return count, nil
}

// modelImages are the image types a model is given as images; any other
// image is answered by its URL.
var modelImages = []string{"image/png", "image/jpeg", "image/gif", "image/webp"}

// extension is the extension a snapshot of the file at path is kept under:
// the file's own, letters and digits alone, or .bin.
func extension(path string) string {
	ext := filepath.Ext(path)
	if len(ext) < 2 || len(ext) > 16 || strings.ContainsFunc(ext[1:], func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		return ".bin"
	}
	return ext
}

// sweep removes the media snapshots in dir older than mediaKeptFor, their
// URLs past expiring: every file but the .out files, which are kept.
func sweep(dir string, now time.Time) {
	entries, _ := os.ReadDir(dir)
	for _, entry := range entries {
		if filepath.Ext(entry.Name()) == ".out" {
			continue
		}
		if info, err := entry.Info(); err == nil && now.Sub(info.ModTime()) > mediaKeptFor {
			_ = os.Remove(filepath.Join(dir, entry.Name()))
		}
	}
}

// sized is a size as OpenCode says it: 1.5 MB, or 49 KB rounded up.
func sized(bytes int) string {
	if bytes >= 1024*1024 {
		return strconv.FormatFloat(float64(bytes)/1024/1024, 'f', 1, 64) + " MB"
	}
	return strconv.Itoa((bytes+1023)/1024) + " KB"
}

// thousands is n with a comma between each three digits, as en-US writes it.
func thousands(n int) string {
	digits := strconv.Itoa(n)
	for i := len(digits) - 3; i > 0; i -= 3 {
		digits = digits[:i] + "," + digits[i:]
	}
	return digits
}

// plural is one for a count of 1, many for any other.
func plural(count int, one, many string) string {
	if count == 1 {
		return one
	}
	return many
}

// missing is OpenCode's answer to a path that is not there: File not found,
// and up to three names in its folder close to the one asked for; when the
// folder itself is not there, the first missing folder and the nearest one
// that is, with names in it close to the missing one's.
func missing(input, absolute string) string {
	didYouMean := func(suggestions []string) []string {
		if len(suggestions) == 0 {
			return nil
		}
		return []string{"Did you mean one of these?\n" + strings.Join(suggestions[:min(len(suggestions), 3)], "\n")}
	}
	folder := filepath.Dir(absolute)
	names, err := listNames(folder)
	if err == nil {
		var suggestions []string
		for _, name := range similar(names, filepath.Base(input)) {
			suggestions = append(suggestions, filepath.Join(filepath.Dir(input), name))
		}
		return strings.Join(append([]string{"File not found: " + input}, didYouMean(suggestions)...), "\n\n")
	}
	for child, parent := folder, filepath.Dir(folder); parent != child && os.IsNotExist(err); child, parent = parent, filepath.Dir(parent) {
		names, err = listNames(parent)
		if err == nil {
			var suggestions []string
			for _, name := range similar(names, filepath.Base(child)) {
				suggestions = append(suggestions, filepath.Join(parent, name))
			}
			return strings.Join(append([]string{
				"File not found: " + input,
				"The folder " + child + " does not exist. The nearest folder that does is " + parent + ".",
			}, didYouMean(suggestions)...), "\n\n")
		}
	}
	return "File not found: " + input
}

// listNames is the names in the folder at dir.
func listNames(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	names := make([]string, len(entries))
	for i, entry := range entries {
		names[i] = entry.Name()
	}
	return names, nil
}

// similar is up to three of names close to requested, OpenCode's ranking:
// the same name but for case, then the same stem with another extension,
// then one containing the other, then a typo in the stem, nearest first.
func similar(names []string, requested string) []string {
	name := strings.ToLower(requested)
	wanted := stem(name)
	typos := 2
	switch length := utf8.RuneCountInString(wanted); {
	case length < 3:
		typos = 0
	case length < 5:
		typos = 1
	}
	tier := func(candidate string) int {
		if candidate == name {
			return 1
		}
		if canonical(candidate) == canonical(name) {
			return 0
		}
		found := stem(candidate)
		if found == wanted {
			return 2
		}
		if min(utf8.RuneCountInString(found), utf8.RuneCountInString(wanted)) >= 3 &&
			(strings.Contains(candidate, name) || strings.Contains(name, candidate) || strings.Contains(found, wanted) || strings.Contains(wanted, found)) {
			return 3
		}
		if difference := utf8.RuneCountInString(found) - utf8.RuneCountInString(wanted); typos > 0 && max(difference, -difference) <= typos && editDistance(found, wanted) <= typos {
			return 4
		}
		return 0
	}
	type ranked struct {
		entry          string
		rank, distance int
	}
	var matches []ranked
	for _, entry := range names {
		if entry == requested {
			continue
		}
		if rank := tier(strings.ToLower(entry)); rank > 0 {
			matches = append(matches, ranked{entry, rank, editDistance(strings.ToLower(entry), name)})
		}
	}
	slices.SortFunc(matches, func(a, b ranked) int {
		return cmp.Or(cmp.Compare(a.rank, b.rank), cmp.Compare(a.distance, b.distance), strings.Compare(a.entry, b.entry))
	})
	var found []string
	for _, match := range matches[:min(len(matches), 3)] {
		found = append(found, match.entry)
	}
	return found
}

// canonical is name with the characters that only look alike made alike:
// composed, its no-break spaces spaces, its curly single quotes straight.
func canonical(name string) string {
	return strings.NewReplacer("\u00a0", " ", "\u202f", " ", "\u2018", "'", "\u2019", "'").Replace(norm.NFC.String(name))
}

// stem is name without its extension, as Node's path.extname finds one: the
// last dot's, unless it begins the name.
func stem(name string) string {
	if dot := strings.LastIndexByte(name, '.'); dot > 0 {
		return name[:dot]
	}
	return name
}

// editDistance is the Levenshtein distance between a and b, by rune.
func editDistance(a, b string) int {
	ar, br := []rune(a), []rune(b)
	previous := make([]int, len(br)+1)
	for j := range previous {
		previous[j] = j
	}
	for i := 1; i <= len(ar); i++ {
		current := make([]int, len(br)+1)
		current[0] = i
		for j := 1; j <= len(br); j++ {
			substitution := previous[j-1]
			if ar[i-1] != br[j-1] {
				substitution++
			}
			current[j] = min(previous[j]+1, current[j-1]+1, substitution)
		}
		previous = current
	}
	return previous[len(br)]
}
