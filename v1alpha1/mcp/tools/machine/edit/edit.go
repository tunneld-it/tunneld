// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

// Package edit is the edit tool: a string in a file on this machine replaced.
package edit

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tool"
	"github.com/tunneld-it/tunneld/v1alpha1/mcp/tools/machine/write"
)

// Tool is edit.
var Tool = tool.New(sdk.Tool{
	Name:        "edit",
	Title:       "Edit a file",
	Description: "Edit the contents of a file by finding and replacing exact text. When editing text from Read output, preserve the exact indentation (tabs or spaces) and omit the line-number prefix, such as `1: `. Never include the prefix in oldString or newString. Write line breaks as \\n; the file's existing CRLF or LF line endings are matched and preserved. To change line endings themselves, make oldString and newString differ only in \\r; that edit applies to the exact bytes. If there is no exact match, the edit retries while ignoring typographic quote, dash, and space variants, then trailing whitespace on each line. The edit fails if oldString is not found. By default, oldString must identify a UNIQUE location. Multiple matches FAIL unless replaceAll is true. Add more surrounding context to disambiguate, or set replaceAll to true to replace every occurrence. Use replaceAll when the change should apply to every occurrence, such as renaming a variable.",
	// Changes a file in place.
	Annotations: &sdk.ToolAnnotations{DestructiveHint: new(true), OpenWorldHint: new(false)},
}, run, tool.Attributes[In, Out]{})

// In is what edit takes.
type In struct {
	Path       string `json:"path" jsonschema:"File to edit"`
	OldString  string `json:"oldString" jsonschema:"Exact text to find and replace"`
	NewString  string `json:"newString" jsonschema:"Text to replace oldString with (must differ from oldString)"`
	ReplaceAll bool   `json:"replaceAll,omitempty" jsonschema:"Whether to replace every occurrence of oldString. When false, oldString must match exactly once. Defaults to false."`
}

// Out is what edit answers: Claude Code's FileEditOutput, less what only its
// own UI reads (userModified, gitDiff, staged) and originalFile, the whole file
// before, with how many occurrences were replaced, which OpenCode says. The
// text the model reads is OpenCode's:
//
//	Edited <path> (1 replacement)
//	Edited <path> (3 replacements)
type Out struct {
	FilePath        string `json:"filePath" jsonschema:"The file path that was edited"`
	OldString       string `json:"oldString" jsonschema:"The original string that was replaced"`
	NewString       string `json:"newString" jsonschema:"The new string that replaced it"`
	ReplaceAll      bool   `json:"replaceAll" jsonschema:"Whether all occurrences were replaced"`
	Replacements    int    `json:"replacements" jsonschema:"How many occurrences were replaced"`
	StructuredPatch []struct {
		OldStart int      `json:"oldStart"`
		OldLines int      `json:"oldLines"`
		NewStart int      `json:"newStart"`
		NewLines int      `json:"newLines"`
		Lines    []string `json:"lines"`
	} `json:"structuredPatch" jsonschema:"Diff patch showing the changes"`
}

// run edits in.Path as OpenCode's edit does, finding oldString and putting
// newString in its place in tunneld, then writing what that makes through
// write, so the agent shell shows the whole file written and the patch says
// what changed. Every refusal is OpenCode's.
func run(c tool.Context, ctx context.Context, req *sdk.CallToolRequest, in In) (*sdk.CallToolResult, Out, error) {
	start := time.Now()
	out := Out{OldString: in.OldString, NewString: in.NewString, ReplaceAll: in.ReplaceAll}
	refuse := func(text string) (*sdk.CallToolResult, Out, error) {
		c.Logged(ctx, "edit", "refused", start)
		return &sdk.CallToolResult{IsError: true, Content: []sdk.Content{&sdk.TextContent{Text: text}}}, out, nil
	}
	if in.OldString == in.NewString {
		return refuse("No changes to apply: oldString and newString are identical.")
	}
	if in.OldString == "" {
		return refuse("oldString must not be empty. Use write to create or overwrite a file.")
	}
	path, err := filepath.Abs(in.Path)
	if err != nil {
		return refuse("Unable to edit " + in.Path + ": " + err.Error())
	}
	switch info, err := os.Stat(path); {
	case os.IsNotExist(err):
		return refuse("File not found: " + in.Path)
	case err != nil:
		return refuse("Unable to edit " + in.Path + ": " + err.Error())
	case info.IsDir():
		return refuse("Path is a directory, not a file: " + in.Path)
	}
	read, err := os.ReadFile(path)
	if err != nil {
		return refuse("Unable to edit " + in.Path + ": " + err.Error())
	}
	if !utf8.Valid(read) {
		return refuse("Unable to edit " + in.Path + ": it is not valid UTF-8 text")
	}
	source := string(read)

	// Strings that differ only in \r ask to change line endings themselves,
	// so they apply to the exact bytes. Every other edit matches the LF view
	// read shows the model and keeps the file's endings.
	endingsOnly := strings.ReplaceAll(in.OldString, "\r", "") == strings.ReplaceAll(in.NewString, "\r", "")
	var matches []span
	replace := func(span) string { return in.NewString }
	if endingsOnly {
		matches = occurrences([]rune(source), []rune(in.OldString))
	} else {
		matches, replace = matchView(source, in.OldString, in.NewString)
	}
	out.Replacements = len(matches)
	if len(matches) == 0 {
		text := "Could not find oldString in " + in.Path + ". It must match exactly, including whitespace and indentation."
		if hint := missHint(source, in.OldString, in.NewString); hint != "" {
			text += "\n\n" + hint
		}
		return refuse(text)
	}
	if len(matches) > 1 && !in.ReplaceAll {
		return refuse("Found " + strconv.Itoa(len(matches)) + " matches for oldString, but expected exactly one. Add more surrounding context to make oldString unique, or set replaceAll to true to replace every occurrence.")
	}
	runes := []rune(source)
	var replaced strings.Builder
	from := 0
	for _, match := range matches {
		replaced.WriteString(string(runes[from:match.start]))
		replaced.WriteString(replace(match))
		from = match.end
	}
	replaced.WriteString(string(runes[from:]))
	if replaced.String() == source {
		if endingsOnly {
			return refuse("No changes to apply: " + in.Path + " already has those line endings.")
		}
		return refuse("No changes to apply: the edit leaves " + in.Path + " unchanged. Line endings follow the file; to change them, write \\r explicitly in oldString or newString.")
	}

	result, written, err := write.Run(c, ctx, req, write.In{Path: in.Path, Content: replaced.String()})
	if err != nil || result.IsError {
		c.Logged(ctx, "edit", "refused", start)
		return result, out, err
	}
	out.FilePath, out.StructuredPatch = written.FilePath, written.StructuredPatch
	text := "Edited " + written.FilePath + " (" + strconv.Itoa(len(matches)) + " replacement)"
	if len(matches) != 1 {
		text = "Edited " + written.FilePath + " (" + strconv.Itoa(len(matches)) + " replacements)"
	}
	c.Logged(ctx, "edit", "edited", start)
	return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: text}}}, out, nil
}

// span is where a match is, in runes, start to end.
type span struct{ start, end int }

// typographic is what a character reads as when a match ignores
// typographic variants, OpenCode's: curly quotes straight, every dash a
// hyphen-minus, every space a space. Each is one rune for one, so offsets
// into the text hold.
func typographic(r rune) rune {
	switch r {
	case '‘', '’', '‚', '‛':
		return '\''
	case '“', '”', '„', '‟':
		return '"'
	case '‐', '‑', '‒', '–', '—', '―', '−':
		return '-'
	case '\u00A0', '\u202F', '\u205F', '\u3000':
		return ' '
	}
	if r >= '\u2002' && r <= '\u200A' {
		return ' '
	}
	return r
}

// plain is runes with each typographic variant as typographic reads it.
func plain(runes []rune) []rune {
	read := make([]rune, len(runes))
	for i, r := range runes {
		read[i] = typographic(r)
	}
	return read
}

// trimmed is runes without the whitespace that ends it, as JavaScript's
// trimEnd sees whitespace.
func trimmed(runes []rune) []rune {
	end := len(runes)
	for end > 0 {
		r := runes[end-1]
		if !(unicode.Is(unicode.Zs, r) || strings.ContainsRune("\t\v\f\n\r\u00A0\uFEFF\u2028\u2029", r)) {
			break
		}
		end--
	}
	return runes[:end]
}

// occurrences is each place search is in content, none overlapping.
func occurrences(content, search []rune) []span {
	var found []span
	for offset := 0; offset+len(search) <= len(content); {
		if slices.Equal(content[offset:offset+len(search)], search) {
			found = append(found, span{offset, offset + len(search)})
			offset += len(search)
			continue
		}
		offset++
	}
	return found
}

// lineOccurrences is each run of whole lines in content that is search's,
// line for line, but for whitespace each ends with and typographic
// variants, none overlapping: a search that ends with a newline matches
// through its last line's, one that does not up to its last line's text,
// before any \r.
func lineOccurrences(content, search []rune) []span {
	type line struct {
		start, end, textEnd int
		text                []rune
		newline             bool
	}
	var lines []line
	for start := 0; start < len(content); {
		end := slices.Index(content[start:], '\n')
		newline := end >= 0
		if newline {
			end += start + 1
		} else {
			end = len(content)
		}
		text := content[start:end]
		if newline {
			text = text[:len(text)-1]
		}
		textEnd := start + len(text)
		if len(text) > 0 && text[len(text)-1] == '\r' {
			textEnd--
		}
		lines = append(lines, line{start, end, textEnd, text, newline})
		start = end
	}
	expected := strings.Split(string(search), "\n")
	endsWithNewline := len(search) > 0 && search[len(search)-1] == '\n'
	if endsWithNewline {
		expected = expected[:len(expected)-1]
	}
	var found []span
	for index := range lines {
		if index+len(expected) > len(lines) {
			break
		}
		actual := lines[index : index+len(expected)]
		alike := true
		for i, line := range actual {
			if !slices.Equal(plain(trimmed(line.text)), plain(trimmed([]rune(expected[i])))) {
				alike = false
				break
			}
		}
		last := actual[len(actual)-1]
		if !alike || endsWithNewline && !last.newline {
			continue
		}
		candidate := span{lines[index].start, last.textEnd}
		if endsWithNewline {
			candidate.end = last.end
		}
		if !slices.ContainsFunc(found, func(match span) bool { return match.end > candidate.start && match.start < candidate.end }) {
			found = append(found, candidate)
		}
	}
	return found
}

// matchView finds search in the LF view of source read shows the model,
// exactly, then ignoring typographic variants, then whitespace ending each
// line, and maps each match back to source; what replaces one keeps the
// line endings of the region it replaces.
func matchView(source, oldString, newString string) ([]span, func(span) string) {
	hasCR := strings.Contains(source, "\r")
	view := source
	if hasCR {
		view = strings.ReplaceAll(source, "\r\n", "\n")
	}
	search := []rune(strings.ReplaceAll(oldString, "\r\n", "\n"))
	replacement := strings.ReplaceAll(newString, "\r\n", "\n")
	viewRunes := []rune(view)
	found := occurrences(viewRunes, search)
	if len(found) == 0 {
		found = occurrences(plain(viewRunes), plain(search))
	}
	if len(found) == 0 {
		found = lineOccurrences(viewRunes, search)
	}
	if !hasCR {
		return found, func(span) string { return replacement }
	}
	// Where in the view each \r of a \r\n was taken out.
	sourceRunes := []rune(source)
	var removed []int
	for i := 0; i+1 < len(sourceRunes); i++ {
		if sourceRunes[i] == '\r' && sourceRunes[i+1] == '\n' {
			removed = append(removed, i-len(removed))
		}
	}
	before := func(offset int) int {
		count, _ := slices.BinarySearch(removed, offset)
		return count
	}
	matches := make([]span, len(found))
	for i, match := range found {
		matches[i] = span{match.start + before(match.start), match.end + before(match.end)}
	}
	fileEnding := lineEnding(source, "\n")
	return matches, func(match span) string {
		region := string(sourceRunes[match.start:match.end])
		return withRegionEndings(region, replacement, lineEnding(region, fileEnding))
	}
}

// lineEnding is the line ending text has most of, or fallback when it has
// none, or as many of each.
func lineEnding(text, fallback string) string {
	if !strings.Contains(text, "\r\n") {
		if strings.Contains(text, "\n") {
			return "\n"
		}
		return fallback
	}
	crlf := strings.Count(text, "\r\n")
	lf := strings.Count(text, "\n") - crlf
	switch {
	case crlf == lf:
		return fallback
	case crlf > lf:
		return "\r\n"
	}
	return "\n"
}

// hasBareLF is whether text has a \n with no \r before it.
func hasBareLF(text string) bool {
	for i := 0; i < len(text); i++ {
		if text[i] == '\n' && (i == 0 || text[i-1] != '\r') {
			return true
		}
	}
	return false
}

// lineBreak is a line ending, \r\n or \n.
var lineBreak = regexp.MustCompile(`\r?\n`)

// withRegionEndings is replacement's lines joined by the endings of the
// region it replaces: a line it keeps, or changes in place, takes that
// line's ending, and one beyond those takes fallback, so a file of mixed
// endings keeps them where an edit leaves its lines be.
func withRegionEndings(region, replacement, fallback string) string {
	switch {
	case !strings.Contains(replacement, "\n"):
		return replacement
	case !strings.Contains(region, "\n"):
		return strings.ReplaceAll(replacement, "\n", fallback)
	case fallback == "\n" && !strings.Contains(region, "\r\n"):
		return replacement
	case fallback == "\r\n" && !hasBareLF(region):
		return strings.ReplaceAll(replacement, "\n", "\r\n")
	}
	before := lineBreak.Split(region, -1)
	endings := lineBreak.FindAllString(region, -1)
	after := strings.Split(replacement, "\n")
	key := func(line string) string { return string(plain(trimmed([]rune(line)))) }
	keys := func(lines []string) []string {
		keyed := make([]string, len(lines))
		for i, line := range lines {
			keyed[i] = key(line)
		}
		return keyed
	}
	source := alignLines(keys(before), keys(after))
	var joined strings.Builder
	for i, line := range after {
		joined.WriteString(line)
		if i == len(after)-1 {
			break
		}
		if source[i] >= 0 && source[i] < len(endings) {
			joined.WriteString(endings[source[i]])
		} else {
			joined.WriteString(fallback)
		}
	}
	return joined.String()
}

// alignLines is, for each line of after, the index of the line of before it
// keeps, by their longest common subsequence, or, between kept lines, the
// line it takes the place of; -1 for one with no counterpart.
func alignLines(before, after []string) []int {
	width := len(after) + 1
	table := make([]int, (len(before)+1)*width)
	for i := len(before) - 1; i >= 0; i-- {
		for j := len(after) - 1; j >= 0; j-- {
			if before[i] == after[j] {
				table[i*width+j] = table[(i+1)*width+j+1] + 1
			} else {
				table[i*width+j] = max(table[(i+1)*width+j], table[i*width+j+1])
			}
		}
	}
	result := make([]int, len(after))
	for j := range result {
		result[j] = -1
	}
	var gapBefore, gapAfter []int
	flush := func() {
		for k, j := range gapAfter {
			if k < len(gapBefore) {
				result[j] = gapBefore[k]
			}
		}
		gapBefore, gapAfter = nil, nil
	}
	i, j := 0, 0
	for i < len(before) && j < len(after) {
		if before[i] == after[j] {
			flush()
			result[j] = i
			i, j = i+1, j+1
			continue
		}
		if table[(i+1)*width+j] >= table[i*width+j+1] {
			gapBefore = append(gapBefore, i)
			i++
		} else {
			gapAfter = append(gapAfter, j)
			j++
		}
	}
	for ; i < len(before); i++ {
		gapBefore = append(gapBefore, i)
	}
	for ; j < len(after); j++ {
		gapAfter = append(gapAfter, j)
	}
	flush()
	return result
}

// hintLines and hintLineLength bound the closest lines a miss shows: how
// many, and how much of each.
const (
	hintLines      = 12
	hintLineLength = 200
)

// missHint is, for an oldString not found, what helps the next try without
// reading the file again: that newString is in it already, an edit likely
// applied, or the lines closest to oldString, numbered as read numbers
// them. Lines vote for where oldString starts when they match but for
// whitespace, at least half agreeing; only the span from the first line
// that matched to the last is shown, so padding oldString shows no more of
// the file. Empty, with nothing to say.
func missHint(source, oldString, newString string) string {
	view := strings.ReplaceAll(source, "\r\n", "\n")
	replacement := strings.ReplaceAll(newString, "\r\n", "\n")
	if utf8.RuneCountInString(strings.TrimSpace(replacement)) >= 20 && strings.Contains(string(plain([]rune(view))), string(plain([]rune(replacement)))) {
		return "newString is already in the file, so this edit may already be applied."
	}
	key := func(line string) string { return strings.Join(strings.Fields(string(plain([]rune(line)))), " ") }
	distinct := func(line string) bool {
		return strings.ContainsFunc(line, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsNumber(r) })
	}
	lines := strings.Split(view, "\n")
	search := strings.Split(strings.ReplaceAll(oldString, "\r\n", "\n"), "\n")
	positions := map[string][]int{}
	for index, line := range lines {
		if value := key(line); distinct(value) {
			positions[value] = append(positions[value], index)
		}
	}
	// The start each line votes for, in the order first voted for, so a tie
	// goes to the first, as OpenCode's does.
	votes := map[int]int{}
	var voted []int
	wanted := 0
	for offset, line := range search {
		value := key(line)
		if !distinct(value) {
			continue
		}
		wanted++
		for _, index := range positions[value] {
			if _, ok := votes[index-offset]; !ok {
				voted = append(voted, index-offset)
			}
			votes[index-offset]++
		}
	}
	start, count := 0, 0
	for _, candidate := range voted {
		if votes[candidate] > count {
			start, count = candidate, votes[candidate]
		}
	}
	if count == 0 || count*2 < wanted {
		return ""
	}
	var matched []int
	for offset, line := range search {
		value, index := key(line), start+offset
		if value != "" && index >= 0 && index < len(lines) && key(lines[index]) == value {
			matched = append(matched, index)
		}
	}
	if len(matched) == 0 {
		return ""
	}
	from := matched[0]
	to := min(matched[len(matched)-1]+1, from+hintLines)
	hint := []string{"The closest lines in the file:"}
	for index, line := range lines[from:to] {
		if runes := []rune(line); len(runes) > hintLineLength {
			line = string(runes[:hintLineLength]) + "…"
		}
		hint = append(hint, strconv.Itoa(from+index+1)+": "+line)
	}
	return strings.Join(hint, "\n")
}
