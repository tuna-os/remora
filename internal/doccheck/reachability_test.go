// Package doccheck keeps the documentation reachable from the documentation.
//
// It is a test-only package: `go test ./...` runs it, while `go build ./...`
// has nothing to compile. A tracked docs/**/*.md page is reachable when
// another tracked Markdown file links to it with a relative link, or links to
// one of its parent directories. Links inside fenced code blocks and code spans
// do not count. Draft proposals under docs/proposals/ are the one archive
// exception. See https://github.com/tuna-os/brussels/issues/309.
package doccheck

import (
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

type allowEntry struct {
	prefix string
	reason string
}

// allowlist holds documentation trees that are deliberately not indexed.
// Every entry needs a reason, and TestAllowlistEntries checks that its path
// still exists.
var allowlist = []allowEntry{
	{
		prefix: "docs/proposals/",
		reason: "Draft design proposals, not user-facing pages; archive exception accepted in tuna-os/brussels#309.",
	},
}

type markdownFile struct {
	path string // slash-separated path from the repository root
	body string
}

var (
	inlineLinkRE = regexp.MustCompile(`(!?)\[[^\]\n]*\]\([ \t]*<?([^\s<>)]+)>?(?:[ \t]+(?:"[^"]*"|'[^']*'))?[ \t]*\)`)
	refDefRE     = regexp.MustCompile(`(?m)^[ \t]{0,3}\[[^\]\n]+\]:[ \t]*<?([^\s<>)]+)>?(?:[ \t]+(?:"[^"]*"|'[^']*'))?[ \t]*(?:$|\n)`)
	schemeRE     = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*:`)
)

func TestDocsPagesHaveInboundLinks(t *testing.T) {
	root := repoRoot(t)
	tracked := trackedMarkdown(t, root)
	if len(tracked) == 0 {
		t.Fatal("no tracked Markdown files found; cannot check docs reachability")
	}

	files := make([]markdownFile, 0, len(tracked))
	for _, name := range tracked {
		body, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(name)))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		files = append(files, markdownFile{path: name, body: string(body)})
	}

	orphans := unreachablePages(files, allowlist)
	if len(orphans) > 0 {
		t.Fatalf("these docs pages have no relative Markdown link from another tracked .md file; "+
			"link them from README.md or another doc, or add their directory to allowlist with a reason:\n  %s",
			strings.Join(orphans, "\n  "))
	}
}

func TestAllowlistEntries(t *testing.T) {
	root := repoRoot(t)
	for _, entry := range allowlist {
		if strings.TrimSpace(entry.reason) == "" {
			t.Errorf("allowlist entry %q has no reason", entry.prefix)
		}
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(entry.prefix))); err != nil {
			t.Errorf("allowlist entry %q no longer exists; remove it: %v", entry.prefix, err)
		}
	}
}

// The acceptance cases: one unlinked page must fail, and one page reached
// only through a directory link must pass.
func TestUnlinkedPageIsReported(t *testing.T) {
	files := []markdownFile{
		{path: "README.md", body: "[index](docs/README.md)\n"},
		{path: "docs/README.md", body: "[guide](guide.md)\n"},
		{path: "docs/guide.md", body: "# Guide\n"},
		{path: "docs/orphan.md", body: "# Orphan\n"},
	}
	assertUnreachable(t, files, nil, []string{"docs/orphan.md"})
}

func TestPageLinkedThroughDirectoryIsReachable(t *testing.T) {
	files := []markdownFile{
		{path: "README.md", body: "[guides](docs/guides/)\n"},
		{path: "docs/guides/setup.md", body: "# Setup\n"},
	}
	assertUnreachable(t, files, nil, nil)
}

func TestLinksInFencesAndCodeSpansDoNotCount(t *testing.T) {
	files := []markdownFile{
		{path: "README.md", body: "`[x](docs/x.md)`\n\n```markdown\n[y](docs/y.md)\n```\n"},
		{path: "docs/x.md", body: "# x\n"},
		{path: "docs/y.md", body: "# y\n"},
	}
	assertUnreachable(t, files, nil, []string{"docs/x.md", "docs/y.md"})
}

func TestImageEmbedsDoNotCountAsLinks(t *testing.T) {
	files := []markdownFile{
		{path: "README.md", body: "![diagram](docs/diagram.md)\n"},
		{path: "docs/diagram.md", body: "# Diagram source\n"},
	}
	assertUnreachable(t, files, nil, []string{"docs/diagram.md"})
}

func TestSelfLinkDoesNotMakeAPageReachable(t *testing.T) {
	files := []markdownFile{
		{path: "docs/self.md", body: "[me](self.md)\n"},
	}
	assertUnreachable(t, files, nil, []string{"docs/self.md"})
}

func TestAllowlistSkipsProposalTree(t *testing.T) {
	files := []markdownFile{
		{path: "docs/proposals/0001-example.md", body: "# Draft\n"},
	}
	assertUnreachable(t, files, allowlist, nil)
}

func TestResolveLink(t *testing.T) {
	cases := []struct {
		source string
		raw    string
		want   string
		ok     bool
	}{
		{"docs/README.md", "guide.md", "docs/guide.md", true},
		{"docs/README.md", "guide.md#install", "docs/guide.md", true},
		{"docs/README.md", "guide.md?plain=1#install", "docs/guide.md", true},
		{"docs/guide.md", "../README.md", "README.md", true},
		{"docs/guide.md", "sub/", "docs/sub", true},
		{"docs/README.md", "/docs/guide.md", "docs/guide.md", true},
		{"docs/README.md", "./guide.md", "docs/guide.md", true},
		{"docs/README.md", "my%20guide.md", "docs/my guide.md", true},
		{"docs/README.md", "#section", "", false},
		{"docs/README.md", "https://example.org/guide.md", "", false},
		{"docs/README.md", "mailto:docs@example.org", "", false},
		{"docs/README.md", "//example.org/guide.md", "", false},
		{"docs/README.md", "../../outside.md", "", false},
		{"docs/README.md", "/../../outside.md", "", false},
	}
	for _, tc := range cases {
		got, ok := resolveLink(tc.source, tc.raw)
		if got != tc.want || ok != tc.ok {
			t.Errorf("resolveLink(%q, %q) = %q, %v; want %q, %v",
				tc.source, tc.raw, got, ok, tc.want, tc.ok)
		}
	}
}

func assertUnreachable(t *testing.T, files []markdownFile, allow []allowEntry, want []string) {
	t.Helper()
	got := unreachablePages(files, allow)
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("unreachablePages() = %v; want %v", got, want)
	}
}

// repoRoot walks up from the package directory to the module root.
func repoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("get working directory: %v", err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatalf("no go.mod above %s", dir)
		}
		dir = parent
	}
}

// trackedMarkdown returns the regular tracked *.md files, slash-separated.
func trackedMarkdown(t *testing.T, root string) []string {
	t.Helper()
	cmd := exec.Command("git", "-C", root, "ls-files", "-z", "--", "*.md")
	out, err := cmd.Output()
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			t.Fatalf("git ls-files: %v: %s", err, exitErr.Stderr)
		}
		t.Fatalf("git ls-files: %v", err)
	}

	var files []string
	for _, name := range strings.Split(string(out), "\x00") {
		if name == "" {
			continue
		}
		info, err := os.Stat(filepath.Join(root, filepath.FromSlash(name)))
		if err != nil {
			if os.IsNotExist(err) {
				continue // tracked but absent from this checkout
			}
			t.Fatalf("stat %s: %v", name, err)
		}
		if info.Mode().IsRegular() {
			files = append(files, path.Clean(filepath.ToSlash(name)))
		}
	}
	sort.Strings(files)
	return files
}

// unreachablePages returns the docs/**/*.md pages that no other tracked
// Markdown file links to, either directly or through a parent directory.
func unreachablePages(files []markdownFile, allow []allowEntry) []string {
	linked := make(map[string]bool)
	for _, file := range files {
		for _, raw := range linkTargets(file.body) {
			dest, ok := resolveLink(file.path, raw)
			if ok && dest != file.path {
				linked[dest] = true
			}
		}
	}

	var orphans []string
	for _, file := range files {
		if !isDocsPage(file.path) || isAllowlisted(file.path, allow) {
			continue
		}
		if !isLinked(file.path, linked) {
			orphans = append(orphans, file.path)
		}
	}
	sort.Strings(orphans)
	return orphans
}

func isDocsPage(name string) bool {
	return strings.HasPrefix(name, "docs/") && strings.HasSuffix(name, ".md")
}

func isAllowlisted(name string, allow []allowEntry) bool {
	for _, entry := range allow {
		if entry.prefix == name || strings.HasPrefix(name, entry.prefix) {
			return true
		}
	}
	return false
}

// isLinked reports whether page itself or one of its parent directories was
// a link target. A link to docs/guides/ therefore covers every page below it.
func isLinked(page string, linked map[string]bool) bool {
	for dest := range linked {
		if page == dest || strings.HasPrefix(page, dest+"/") {
			return true
		}
	}
	return false
}

// linkTargets extracts inline links and reference definitions from Markdown
// after removing fenced code blocks and code spans.
func linkTargets(markdown string) []string {
	text := stripCodeSpans(stripFences(markdown))
	var targets []string
	for _, match := range inlineLinkRE.FindAllStringSubmatch(text, -1) {
		if match[1] == "!" {
			continue // an image embed is not a link to a page
		}
		targets = append(targets, match[2])
	}
	for _, match := range refDefRE.FindAllStringSubmatch(text, -1) {
		targets = append(targets, match[1])
	}
	return targets
}

// stripFences blanks lines inside fenced code blocks. The opening fence is a
// run of at least three backticks or tildes indented at most three spaces; the
// closing fence uses the same character and is at least as long.
func stripFences(markdown string) string {
	lines := strings.Split(markdown, "\n")
	kept := make([]string, 0, len(lines))
	var fenceChar byte
	fenceLen := 0

	for _, line := range lines {
		trimmed := strings.TrimLeft(line, " ")
		indented := len(line) - len(trimmed)

		if fenceChar != 0 {
			kept = append(kept, "")
			if indented <= 3 && isClosingFence(trimmed, fenceChar, fenceLen) {
				fenceChar = 0
				fenceLen = 0
			}
			continue
		}

		if indented <= 3 {
			if marker := fenceMarker(trimmed); marker != "" {
				fenceChar = marker[0]
				fenceLen = len(marker)
				kept = append(kept, "")
				continue
			}
		}
		kept = append(kept, line)
	}
	return strings.Join(kept, "\n")
}

func fenceMarker(line string) string {
	if line == "" || (line[0] != '`' && line[0] != '~') {
		return ""
	}
	i := 0
	for i < len(line) && line[i] == line[0] {
		i++
	}
	if i < 3 {
		return ""
	}
	return line[:i]
}

func isClosingFence(line string, char byte, minLen int) bool {
	if line == "" || line[0] != char {
		return false
	}
	i := 0
	for i < len(line) && line[i] == char {
		i++
	}
	return i >= minLen && strings.Trim(line[i:], " \t") == ""
}

// stripCodeSpans replaces inline code span contents with spaces, keeping
// newlines so link parsing cannot join text across lines. Unmatched backtick
// runs are literal text, as in CommonMark.
func stripCodeSpans(text string) string {
	var out strings.Builder
	for i := 0; i < len(text); {
		if text[i] != '`' {
			out.WriteByte(text[i])
			i++
			continue
		}

		openEnd := i
		for openEnd < len(text) && text[openEnd] == '`' {
			openEnd++
		}
		ticks := openEnd - i

		closeStart := -1
		for j := openEnd; j < len(text); {
			if text[j] != '`' {
				j++
				continue
			}
			runEnd := j
			for runEnd < len(text) && text[runEnd] == '`' {
				runEnd++
			}
			if runEnd-j == ticks {
				closeStart = j
				break
			}
			j = runEnd
		}

		if closeStart < 0 {
			out.WriteString(text[i:openEnd])
			i = openEnd
			continue
		}

		for _, char := range []byte(text[i : closeStart+ticks]) {
			if char == '\n' {
				out.WriteByte('\n')
			} else {
				out.WriteByte(' ')
			}
		}
		i = closeStart + ticks
	}
	return out.String()
}

// resolveLink resolves a link target from the directory of source. It returns
// a slash-separated repository path. URL targets, bare anchors, and targets
// escaping the repository are not relative links to repository files.
func resolveLink(source, raw string) (string, bool) {
	target := strings.TrimSpace(raw)
	if i := strings.IndexAny(target, "?#"); i >= 0 {
		target = target[:i]
	}
	if target == "" || schemeRE.MatchString(target) || strings.HasPrefix(target, "//") {
		return "", false
	}
	if decoded, err := url.PathUnescape(target); err == nil {
		target = decoded
	}

	var parts []string
	if !strings.HasPrefix(target, "/") {
		base := strings.Trim(path.Dir(source), "/")
		if base != "" && base != "." {
			parts = strings.Split(base, "/")
		}
	}
	for _, part := range strings.Split(target, "/") {
		switch part {
		case "", ".":
		case "..":
			if len(parts) == 0 {
				return "", false // escapes the repository root
			}
			parts = parts[:len(parts)-1]
		default:
			parts = append(parts, part)
		}
	}
	if len(parts) == 0 {
		return "", false
	}
	return strings.Join(parts, "/"), true
}
