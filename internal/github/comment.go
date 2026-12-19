package github

import (
	"fmt"
	"html"
	"slices"
	"strings"
	"unicode/utf8"
)

const maxCommentLength = 65536 // GitHub's documented PR/issue comment cap

// minReserve is a floor on how much of maxCommentLength each detail-section
// piece assumes is unavailable to it for the verdict line and footer
// (group 0) or a continuation header (later groups) — see reserveFor.
const minReserve = 128

// BuildConsolidatedComment renders results into one or more comment
// bodies, splitting across bodies only when the combined content would
// exceed maxCommentLength. A single Project's Output that alone is too
// large for one body is split across multiple <details> pieces — each
// closing its own code fence before the body ends, and the next piece
// reopening one — rather than losing content to truncation.
//
// There is no summary table. Each Project is one collapsible section
// whose <summary> carries its status and change counts, and GitHub
// renders that summary while the section is collapsed — so a reader scans
// a run without expanding anything, which is the job the table used to do
// (global Requirements 10.2 and 17.3, amended for this).
// maxPartsPerProject caps how many parts one Project's output may take;
// output that would need more is cut at the start (see splitDetailSection).
// pr says whether the pull request is closed and which Locks it holds; the
// footer and the sections' commands follow it.
// notices are command-level caveats — a selector that matched nothing —
// rendered as a GitHub warning alert above the verdict, because they
// change how the verdict should be read. They are variadic so that the
// many callers with nothing to say stay unchanged.
func BuildConsolidatedComment(results []ProjectResult, pr PullRequestLocks, maxPartsPerProject int, notices ...string) []string {
	if len(results) == 0 {
		return nil
	}

	// head is what opens the first body: the notice alert, when there is
	// one, followed by the verdict line it qualifies.
	head := buildNoticeBlock(notices) + buildVerdictLine(results)
	footer := buildFooter(results, pr)
	reserve := reserveFor(head, footer)

	var pieces []section
	for _, r := range results {
		r.closed = pr.Closed
		pieces = append(pieces, splitDetailSection(r, reserve, maxPartsPerProject)...)
	}

	groups := packSections(head, footer, pieces)

	bodies := make([]string, len(groups))
	lastGroup := len(groups) - 1
	for i, group := range groups {
		header := head + "\n\n"
		if i > 0 {
			header = fmt.Sprintf("_(continued %d/%d)_\n\n", i+1, len(groups))
		}

		// The footer describes the run as a whole, so it belongs once, at
		// the end of the last body a reader reaches.
		var groupFooter string
		if i == lastGroup {
			groupFooter = footer
		}

		bodies[i] = clampBody(header, group, groupFooter)
	}

	return bodies
}

// section is one <details> piece together with everything that produced
// it.
//
// The rendered string alone would be enough for assembly, but not for
// clamping: when a body must be cut *into* a section, the cut has to
// rebuild that section from the same builder that emitted it rather than
// parse its own output. Carrying the inputs is what makes that possible
// (Decision 6, tier 2).
type section struct {
	result ProjectResult
	chunk  string
	part   int
	total  int
}

func (s section) render() string {
	return buildDetailSectionPart(s.result, s.chunk, s.part, s.total)
}

// reserveFor returns how much of maxCommentLength a single detail-section
// piece must assume is unavailable to it, regardless of which body it
// lands in.
//
// Both the head (which opens the first body — the notice alert, if any,
// and the verdict line) and the footer (which closes the last) are
// counted, because a piece does not know which body it ends up in and the
// two can land on the same one. A continuation header is a short
// "_(continued N/M)_" line, always smaller than that pair, so reserving
// against them is the conservative choice everywhere.
//
// Counting the notice here is what stops a warning from costing an output
// section: without it the head grows, body 0 overshoots, and clampBody
// drops a section to make room.
func reserveFor(head, footer string) int {
	return max(len(head)+len(footer), minReserve)
}

// splitDetailSection renders r as one or more self-contained <details>
// pieces, each guaranteed to fit within maxCommentLength-reserve on its
// own. A piece never depends on another piece within the same comment
// body to be valid markdown: every piece opens and closes its own code
// fence and <details> tag.
//
// When the output would need more than maxParts pieces, the start of the
// output after its leading run of "@@ turnip: ... @@" lines is cut, whole
// lines at a time, so the rest fits in maxParts pieces, and the line
// "…(<K> earlier lines omitted)" is put right after that run.
func splitDetailSection(r ProjectResult, reserve int, maxParts int) []section {
	budget := maxCommentLength - reserve

	full := buildDetailSectionPart(r, r.Output, 1, 1)
	if len(full) <= budget {
		return []section{{result: r, chunk: r.Output, part: 1, total: 1}}
	}

	// Estimate one piece's non-Output scaffold size using a pessimistic
	// (4-digit) part/total placeholder, so the real "part N/M" suffix -
	// whatever N and M turn out to be - never ends up making a piece a
	// few bytes larger than budgeted. Passing equal part/total also means
	// the estimate includes the next-steps block, which only the final
	// piece carries.
	// The scaffold's fences are the narrowest; fenceGrowth adds what a
	// part's backtick runs can widen them by.
	scaffold := len(buildDetailSectionPart(r, "", 9999, 9999)) + fenceGrowth(r.Output)
	chunkCap := max(budget-scaffold, 1)

	output := r.Output
	if maxParts < 1 {
		maxParts = 1
	}
	chunks := packLines(output, chunkCap)
	keep := maxParts * chunkCap
	// Below floor capOutput keeps nothing more than the leading annotation
	// lines and its omission line, which it never cuts.
	floor := leadingAnnotationLen(r.Output) + maxMarkerLen
	for len(chunks) > maxParts {
		// Parts packed by lines end short of full, so the cap's byte
		// keep can need more parts than the cap: cap to it, and if the
		// result still needs too many, lower it by the bytes the cap's
		// parts left unused and pack again.
		if capped := capOutput(r.Output, keep); capped != output {
			output = capped
		} else if keep <= floor {
			// What is left is what the cap cannot cut: accept the parts
			// it takes, which clampBody still brings under the limit.
			break
		} else {
			used := 0
			for _, c := range chunks[:maxParts] {
				used += len(c)
			}
			keep = max(keep-max(maxParts*chunkCap-used, 1), floor)
			output = capOutput(r.Output, keep)
		}
		chunks = packLines(output, chunkCap)
	}

	pieces := make([]section, 0, len(chunks))
	for i, chunk := range chunks {
		pieces = append(pieces, section{result: r, chunk: chunk, part: i + 1, total: len(chunks)})
	}
	return pieces
}

// packLines splits output into parts of at most size bytes, each ending at
// the end of a whole line. A line longer than size is the only one split
// inside, into pieces that each end between two characters; the line's last
// piece stays open, and the whole lines after it are added to its part while
// they fit. Joined, the parts are exactly output.
func packLines(output string, size int) []string {
	var parts []string
	start := 0 // where the part being filled starts
	for pos := 0; pos < len(output); {
		end := len(output)
		if i := strings.IndexByte(output[pos:], '\n'); i >= 0 {
			end = pos + i + 1
		}
		switch {
		case end-start <= size:
			// The line fits the part being filled.
		case end-pos <= size:
			// It fits a part of its own: close the one before it.
			parts = append(parts, output[start:pos])
			start = pos
		default:
			if pos > start {
				parts = append(parts, output[start:pos])
			}
			for end-pos > size {
				cut := pos + size
				for cut > pos && !utf8.RuneStart(output[cut]) {
					cut--
				}
				if cut == pos { // a character wider than size: take it whole
					cut = pos + 1
					for cut < end && !utf8.RuneStart(output[cut]) {
						cut++
					}
				}
				parts = append(parts, output[pos:cut])
				pos = cut
			}
			start = pos
		}
		pos = end
	}
	if start < len(output) {
		parts = append(parts, output[start:])
	}
	return parts
}

// linesOmittedFormat is the line capOutput puts after the leading
// annotation lines. maxMarkerLen is its length with a pessimistic count.
const (
	linesOmittedFormat = "…(%d earlier lines omitted)\n"
	maxMarkerLen       = len("…( earlier lines omitted)\n") + 20
)

// leadingAnnotationLen returns the length of the run of whole lines at the
// start of output that begin "@@ turnip: " and end " @@".
func leadingAnnotationLen(output string) int {
	n := 0
	for n < len(output) {
		end := strings.IndexByte(output[n:], '\n')
		line := output[n:]
		next := len(output)
		if end >= 0 {
			line = output[n : n+end]
			next = n + end + 1
		}
		if !strings.HasPrefix(line, "@@ turnip: ") || !strings.HasSuffix(line, " @@") {
			break
		}
		n = next
	}
	return n
}

// capOutput shortens output to at most limit bytes, keeping its leading
// annotation lines and its end, and removing whole lines from between.
func capOutput(output string, limit int) string {
	lead := leadingAnnotationLen(output)
	if lead > 0 && !strings.HasSuffix(output[:lead], "\n") {
		return output // only annotation lines, no newline to cut at
	}
	rest := output[lead:]
	keep := max(limit-lead-maxMarkerLen, 0)
	if len(rest) <= keep {
		return output
	}
	cut := keptStart(rest, len(rest)-keep)
	removed := strings.Count(rest[:cut], "\n")
	if cut == len(rest) && !strings.HasSuffix(rest, "\n") {
		removed++
	}
	return output[:lead] + fmt.Sprintf(linesOmittedFormat, removed) + rest[cut:]
}

// keptStart returns where the text kept from the end of s starts, given
// that cut bytes would be removed from its front. A cut inside a line moves
// forward to the start of the next whole line, unless that would leave none
// of the tool's output: when the cut lands in the last tool line (one longer
// than the whole budget), the line's own end is kept instead, from the next
// character boundary, as the Runner does.
func keptStart(s string, cut int) int {
	if cut > 0 && s[cut-1] != '\n' {
		if i := strings.IndexByte(s[cut:], '\n'); i >= 0 && !onlyClosingAnnotation(s[cut+i+1:]) {
			cut += i + 1
		} else {
			for cut < len(s) && !utf8.RuneStart(s[cut]) {
				cut++
			}
		}
	}
	return cut
}

// onlyClosingAnnotation reports whether s holds no tool output: nothing,
// or a single turnip annotation line.
func onlyClosingAnnotation(s string) bool {
	line := strings.TrimSuffix(s, "\n")
	if line == "" {
		return true
	}
	return !strings.Contains(line, "\n") && strings.HasPrefix(line, "@@ turnip: ") && strings.HasSuffix(line, " @@")
}

// fenceGrowth returns how many bytes wider than for empty content the two
// fences around any part of content can be. It counts every run of
// backticks, not only those that open a line, because a part can start
// inside a line, and a run there opens the part's first line.
func fenceGrowth(content string) int {
	longest, run := 0, 0
	for i := 0; i < len(content); i++ {
		if content[i] == '`' {
			run++
			longest = max(longest, run)
		} else {
			run = 0
		}
	}
	_, narrow := fencesFor("", false)
	return 2 * max(longest+1-len(narrow), 0)
}

// chunkOmissionMarker opens a section whose output was cut, inside its
// fence. It carries no "-" or "+" prefix, so a diff-fenced block renders
// it as ordinary context rather than coloring it.
const chunkOmissionMarker = "…(earlier output omitted)\n"

// clampBody assembles one comment body and brings it under
// maxCommentLength, preferring to drop whole sections over cutting into
// one.
//
// Dropping from the front is safe by construction: every section opens
// and closes its own fence and <details>, so removing entire sections
// leaves valid markdown with nothing to repair. Cutting bytes out of a
// packed body could not promise that — a fragment can begin inside a
// fence, inside a <details>, or between them.
//
// What survives is the *end*, because that is where a reader finds the
// verdict's supporting detail and any error: Atlantis truncates the same
// direction for the same reason.
func clampBody(header string, sections []section, footer string) string {
	dropped := 0
	for {
		body := assembleBody(header, sections, footer, dropped)
		if len(body) <= maxCommentLength {
			return body
		}
		if len(sections) > 1 {
			sections = sections[1:]
			dropped++
			continue
		}
		return cutWithinSection(header, sections[0], footer, dropped)
	}
}

// assembleBody renders a body from its parts. The omission note is
// prepended after the drop rather than before it, so the verdict line
// above still describes the whole run rather than the surviving fragment.
func assembleBody(header string, sections []section, footer string, dropped int) string {
	var b strings.Builder
	b.WriteString(header)

	if dropped > 0 {
		b.WriteString(omissionNote(dropped))
		b.WriteString("\n\n")
	}

	rendered := make([]string, len(sections))
	for i, s := range sections {
		rendered[i] = s.render()
	}
	b.WriteString(strings.Join(rendered, "\n\n"))

	if footer != "" {
		b.WriteString("\n\n")
		b.WriteString(footer)
	}

	return b.String()
}

// buildNoticeBlock renders command-level caveats as a GitHub warning
// alert. Every line carries the "> " prefix, including the marker line,
// and nothing is nested inside the block — a code fence or <details>
// indented into the blockquote degrades the whole alert into literal
// "[!WARNING]" text (see configErrorComment, which learned this first).
//
// Inline backticks are safe: they are a span, not a nested element. So is
// the caller's text generally, because selector tokens come from
// strings.Fields and therefore contain no newline that could escape the
// blockquote.
//
// WARNING rather than CAUTION: a selector that matched nothing is the
// author's to fix and leaves nothing in a bad state.
func buildNoticeBlock(notices []string) string {
	if len(notices) == 0 {
		return ""
	}

	var b strings.Builder
	b.WriteString("> [!WARNING]\n")
	for _, n := range notices {
		b.WriteString("> ")
		b.WriteString(n)
		b.WriteString("\n")
	}
	b.WriteString("\n")
	return b.String()
}

func omissionNote(dropped int) string {
	if dropped == 1 {
		return "_(1 earlier section omitted because this comment reached GitHub's size limit)_"
	}
	return fmt.Sprintf("_(%d earlier sections omitted because this comment reached GitHub's size limit)_", dropped)
}

// cutWithinSection is the floor beneath dropping: one section remains and
// it still does not fit, which splitDetailSection normally prevents but
// cannot guarantee — it floors its own chunk arithmetic at one byte, so a
// section whose scaffold alone exceeds the budget produces oversized
// pieces however it is split.
//
// Cutting is acceptable here for the reason it was not acceptable above:
// exactly one section remains, turnip generated its scaffold, and the
// section is rebuilt through buildDetailSectionPart rather than patched
// as text. Nothing is guessed about which elements to reopen.
func cutWithinSection(header string, s section, footer string, dropped int) string {
	empty := s
	empty.chunk = ""
	overhead := len(assembleBody(header, []section{empty}, footer, dropped))

	room := max(maxCommentLength-overhead-len(chunkOmissionMarker)-fenceGrowth(s.chunk), 0)

	chunk := s.chunk
	if len(chunk) > room {
		chunk = chunk[keptStart(chunk, len(chunk)-room):] // keep the end
	}
	s.chunk = chunkOmissionMarker + chunk

	return assembleBody(header, []section{s}, footer, dropped)
}

// packSections greedily groups pieces into comment bodies, keeping each
// body's total content under maxCommentLength. It counts what assembleBody
// adds around the pieces: the header and its blank line (the head for the
// first group, a continuation header for later ones), the blank line
// between pieces, and the footer with its blank line. A group does not know
// whether it is the last, so every group leaves room for the footer.
func packSections(head, footer string, pieces []section) [][]section {
	tail := 0
	if footer != "" {
		tail = len("\n\n") + len(footer)
	}
	continued := len(fmt.Sprintf("_(continued %d/%d)_\n\n", 9999, 9999))

	var groups [][]section
	var current []section
	currentLen := len(head) + len("\n\n") + tail

	for _, piece := range pieces {
		size := len(piece.render())
		if len(current) > 0 {
			if currentLen+len("\n\n")+size > maxCommentLength {
				groups = append(groups, current)
				current = nil
				currentLen = continued + tail
			} else {
				size += len("\n\n")
			}
		}
		current = append(current, piece)
		currentLen += size
	}
	if len(current) > 0 {
		groups = append(groups, current)
	}

	return groups
}

// buildVerdictLine opens the comment with the one sentence a reader needs
// to decide whether to read further.
//
// It states the total change and names only the exceptions — Projects
// that reported no changes, and failures. It deliberately does not also
// report how many Projects had changes: the total implies it, and the
// rows below show it.
func buildVerdictLine(results []ProjectResult) string {
	if len(results) == 1 {
		return singleProjectVerdict(results[0])
	}

	var total, changed, noChanges, failed, unreported int
	for _, r := range results {
		switch {
		case !r.Success:
			failed++
		case r.Changes.Unreported:
			unreported++
		case r.Changes.Any():
			changed++
			total += r.Changes.Total()
		default:
			noChanges++
		}
	}

	// An unreported success is its own category: it never counts as "no
	// changes" (that would be this Slice's bug again) and adds nothing
	// to total, since it has no counts to add.
	var headline string
	switch {
	case failed == len(results):
		headline = fmt.Sprintf("All %d projects failed", len(results))
	case changed > 0:
		headline = fmt.Sprintf("%s across %d projects", changeCount(total), len(results))
	case unreported > 0:
		headline = fmt.Sprintf("Succeeded across %d projects", len(results))
	default:
		headline = fmt.Sprintf("No changes across %d projects", len(results))
	}

	var notes []string
	if noChanges > 0 && (changed > 0 || unreported > 0) {
		notes = append(notes, fmt.Sprintf("%d with no changes", noChanges))
	}
	if unreported > 0 && changed > 0 {
		notes = append(notes, fmt.Sprintf("%d succeeded", unreported))
	}
	if failed > 0 && failed != len(results) {
		notes = append(notes, fmt.Sprintf("%d failed", failed))
	}

	// The bold runs to the end of the headline's own sentence. With notes
	// the headline is a clause and the sentence continues past the bold;
	// without them it is the whole sentence, so its full stop belongs
	// inside — matching the single-Project forms above, which build a
	// complete sentence either way.
	if len(notes) == 0 {
		return "**" + headline + ".**"
	}
	return "**" + headline + "**: " + strings.Join(notes, ", ") + "."
}

// singleProjectVerdict reads as a sentence about one Project rather than
// as arithmetic over a set of one — "4 changes in `infra`", not "4 changes
// across 1 project, 0 with no changes, 0 failed". A repository with one
// Project is the common case, not an edge case.
func singleProjectVerdict(r ProjectResult) string {
	switch {
	case !r.Success:
		return fmt.Sprintf("**`%s` failed.**", r.ProjectName)
	case r.Changes.Unreported:
		return fmt.Sprintf("**Succeeded in `%s`.**", r.ProjectName)
	case r.Changes.Any():
		return fmt.Sprintf("**%s in `%s`.**", changeCount(r.Changes.Total()), r.ProjectName)
	default:
		return fmt.Sprintf("**No changes in `%s`.**", r.ProjectName)
	}
}

func changeCount(n int) string {
	if n == 1 {
		return "1 change"
	}
	return fmt.Sprintf("%d changes", n)
}

// buildFooter closes the comment with what applies to the whole pull
// request: the Locks it holds, the ones this comment's results released,
// and the commands that act on all Projects at once. Empty when nothing is
// held and nothing was released, so a run that touched no Lock says
// nothing about locks.
//
// With pr.Known false the Locks of other Projects are unknown, so the
// footer speaks only for the comment's own results and claims nothing
// about any other Lock.
func buildFooter(results []ProjectResult, pr PullRequestLocks) string {
	held := slices.Clone(pr.Held)
	if !pr.Known {
		held = nil
		for _, r := range results {
			if r.Locked {
				held = append(held, HeldLock{Project: r.ProjectName, Scoped: len(r.ScopeArgs) > 0})
			}
		}
	}
	slices.SortFunc(held, func(a, b HeldLock) int { return strings.Compare(a.Project, b.Project) })

	if pr.Closed {
		return closedFooter(held, pr.Known)
	}

	var released []string
	for _, r := range results {
		if r.LockReleased {
			released = append(released, r.ProjectName)
		}
	}
	slices.Sort(released)

	heldNames := make([]string, len(held))
	for i, h := range held {
		heldNames[i] = h.Project
	}

	var body string
	switch {
	case len(held) == 0 && len(released) == 0:
		return ""
	case len(held) == 0 && pr.Known:
		return fmt.Sprintf("This pull request released its %s on %s and holds no other locks.",
			lockWord(len(released)), nameList(released))
	case len(held) == 0:
		return fmt.Sprintf("This pull request released its %s on %s.", lockWord(len(released)), nameList(released))
	case len(released) == 0:
		body = fmt.Sprintf("This pull request holds %s on %s until applied or released.",
			aLock(len(held)), nameList(heldNames))
	default:
		body = fmt.Sprintf("This pull request released its %s on %s. It still holds %s on %s until applied or released.",
			lockWord(len(released)), nameList(released), aLock(len(held)), nameList(heldNames))
	}

	// Where a held Project's plan recorded arguments, applying replays
	// that scope rather than covering the whole Project, which the counts
	// above do not say on their own.
	//
	// Said in prose, never as a command carrying the arguments: a mutating
	// Operation that supplies its own is refused, so such a suggestion
	// would be offering something turnip rejects.
	for _, h := range held {
		if h.Scoped {
			body += "\nApplying replays the scope each plan recorded, which may be narrower than the whole project."
			break
		}
	}

	return body + "\n`/turnip apply` or `/turnip unlock`"
}

// closedFooter is the footer of a comment posted on a closed pull
// request: it offers no command and no replay sentence.
func closedFooter(held []HeldLock, known bool) string {
	if len(held) == 0 {
		if known {
			return "This pull request is closed and holds no locks."
		}
		return "This pull request is closed."
	}

	var pending, kept []string
	var op string
	for _, h := range held {
		if h.ReleasedAfter != "" {
			pending = append(pending, h.Project)
			op = h.ReleasedAfter
		} else {
			kept = append(kept, h.Project)
		}
	}

	body := "This pull request is closed."
	switch len(pending) {
	case 0:
	case 1:
		body += fmt.Sprintf(" Its lock on %s is released once its running %s finishes.", nameList(pending), op)
	default:
		body += fmt.Sprintf(" Its locks on %s are released once their running operations finish.", nameList(pending))
	}
	switch len(kept) {
	case 0:
	case 1:
		body += fmt.Sprintf(" It still holds a lock on %s. Reopen and close the pull request to release it.", nameList(kept))
	default:
		body += fmt.Sprintf(" It still holds locks on %s. Reopen and close the pull request to release them.", nameList(kept))
	}
	return body
}

// nameList writes Project names in code, comma separated.
func nameList(names []string) string {
	quoted := make([]string, len(names))
	for i, n := range names {
		quoted[i] = "`" + n + "`"
	}
	return strings.Join(quoted, ", ")
}

// lockWord is "lock" for one Project and "locks" for several.
func lockWord(n int) string {
	if n == 1 {
		return "lock"
	}
	return "locks"
}

// aLock is "a lock" for one Project and "locks" for several.
func aLock(n int) string {
	if n == 1 {
		return "a lock"
	}
	return "locks"
}

// buildDetailSectionPart renders one self-contained <details> piece
// carrying chunk (a whole Output, or one slice of a split Output).
// total == 1 omits the "part N/M" suffix entirely, for the common case
// where a Project's Output fits in a single piece.
//
// The next-steps block is attached to the final piece only: repeating it
// on every slice of a split output would be noise, and the reader reaches
// the last piece before deciding what to do.
func buildDetailSectionPart(r ProjectResult, chunk string, part, total int) string {
	summary := summaryLine(r)
	if total > 1 {
		summary += fmt.Sprintf(" (output part %d/%d)", part, total)
	}

	var trailer string
	if part == total {
		trailer = commitLine(r) + blockedNote(r) + lockNote(r) + nextSteps(r)
	}

	open, close := fencesFor(chunk, r.Success)

	return fmt.Sprintf(
		"<details>\n<summary>%s</summary>\n\n%s\n%s\n%s%s\n\n</details>",
		summary, open, chunk, close, trailer,
	)
}

// summaryLine is what a reader sees without expanding anything, so it
// carries the whole per-Project verdict: status, name, Operation, and
// what changed.
//
// It is interpolated into <summary>, an HTML element GitHub does not parse
// markdown inside: code is <code>, not backticks, and every value is
// HTML-escaped — the Project name comes from turnip.yaml, and one carrying
// "</summary>" would otherwise rewrite the comment's structure. Plain
// punctuation joins the parts; the name is in code, as the headline above
// the sections renders it.
//
// Counts are rendered only for a successful Operation. A failure reports
// no usable counts — presenting its zeroes would make a run that never
// completed look like one that planned nothing.
func summaryLine(r ProjectResult) string {
	detail := "failed"
	if r.Success {
		detail = ChangeText(r.Changes)
	}

	line := fmt.Sprintf("%s <code>%s</code>: %s, %s",
		statusMark(r.Success), html.EscapeString(r.ProjectName), html.EscapeString(r.Operation), detail)
	if marker := scopeMarker(r.ScopeArgs); marker != "" {
		line += ", " + marker
	}
	return line
}

// scopeMarkerWidth caps the marker on a line that is already dense. The
// full arguments stay visible in the Project's section, inside the
// execution transcript.
const scopeMarkerWidth = 40

// scopeMarker renders the arguments an Operation ran with, for the text a
// reader sees without expanding anything.
//
// Verbatim and uninterpreted. Slice 20 put "teaching turnip which flags
// affect scope" out of scope because such a list needs updating whenever a
// tool gains a flag; this reports what was passed, and the reader, who
// knows their own tool, decides what it meant.
//
// The arguments come from the trigger comment and land inside <summary>,
// so they are HTML-escaped — which is also what keeps an argument carrying
// "</code>" or a backtick from breaking out. Truncated before escaping, so
// the cut can never land inside an entity such as "&amp;".
func scopeMarker(args []string) string {
	text := ScopeText(args)
	if text == "" {
		return ""
	}
	return "<code>" + html.EscapeString(text) + "</code>"
}

// ChangeText renders an Operation's counts as the comment's summary line
// does: "+1 ~4 -2", "no changes" when all are zero, or "succeeded" when
// they are Unreported, whatever their values (Requirement 5.3). Plain text, shared
// with check run titles so the same outcome reads the same in the comment
// and in the checks list.
func ChangeText(c ChangeCounts) string {
	if c.Unreported {
		return "succeeded"
	}
	if !c.Any() {
		return "no changes"
	}
	return fmt.Sprintf("+%d ~%d -%d", c.Add, c.Change, c.Destroy)
}

// ScopeText renders the arguments an Operation ran with, truncated to the
// width the comment's scope marker uses. Plain text: the comment escapes
// and wraps it for <summary>, and a check run title uses it as-is, since a
// title is not HTML.
func ScopeText(args []string) string {
	if len(args) == 0 {
		return ""
	}
	joined := strings.Join(args, " ")
	if runes := []rune(joined); len(runes) > scopeMarkerWidth {
		joined = string(runes[:scopeMarkerWidth-1]) + "…"
	}
	return joined
}

// nextSteps prints the commands that act on this Project alone.
//
// Each is offered by state rather than from a fixed list: apply only for
// a successful plan whose Lock is still held, unlock only where a Lock is
// actually held. The counts take no part in the apply: a plan with none,
// or whose counts were not reported, still admits the apply when the Lock
// was kept. Nothing here encodes *which* outcomes leave a Lock held; that is
// the lock lifecycle's business, and reading r.Locked rather than
// inferring from r.Success keeps this correct when that lifecycle
// changes.
//
// An unresolved operation name omits its command rather than guessing at
// one, since the names are per-tool and this package has no Plugin
// registry to ask.
func nextSteps(r ProjectResult) string {
	// turnip refuses every command on a closed pull request, so a section
	// posted after the close offers none.
	if r.closed {
		return ""
	}
	var lines []string

	// An unregistered tool leaves both names empty, so it is never taken
	// for a plan. A mutating operation is not the plan's, so it offers none.
	isPlan := r.PlanOperation != "" && r.Operation == r.PlanOperation
	if r.Success && isPlan && r.Locked && r.ApplyOperation != "" {
		lines = append(lines, fmt.Sprintf("- Apply just this project: `/turnip %s %s`", r.ApplyOperation, r.ProjectName))
	}
	if r.PlanOperation != "" {
		lines = append(lines, fmt.Sprintf("- Re-plan it: `/turnip %s %s`", r.PlanOperation, r.ProjectName))
	}
	if r.Locked {
		lines = append(lines, fmt.Sprintf("- Release its lock: `/turnip unlock %s`", r.ProjectName))
	}

	if len(lines) == 0 {
		return ""
	}
	return "\n\n" + strings.Join(lines, "\n")
}

// lockNote renders what happened to this Project's Lock, and why.
//
// It sits in the trailer rather than in Output because Output is
// interpolated *inside* the fenced block — turnip's own voice would be
// styled as tool output — and because Output is what gets split across
// "part N/M", which would bury a Lock state change at the end of the last
// piece, behind a fold.
//
// It precedes nextSteps deliberately: the commands offered there are
// decided by the Lock state this sentence has just explained.
func lockNote(r ProjectResult) string {
	if r.LockNote == "" {
		return ""
	}
	return "\n\n" + r.LockNote
}

// blockedNote names the pull request whose Lock refused this Operation.
// The bare "#N" is what GitHub autolinks, so no URL is read. A holder we
// could not identify is still reported by number only.
func blockedNote(r ProjectResult) string {
	if r.BlockedBy == nil {
		return ""
	}
	return fmt.Sprintf("\n\nLocked by #%d.", r.BlockedBy.Number)
}

// commitLine states which commit's plan a mutating command ran, and when
// that was not the pull request's head, says so. Each commit is its first
// seven characters, bare, so GitHub links it. It renders only for a result
// that ran: a refused one (BlockedBy set) never shows it, and the caller
// sets PlanCommit only when the Runner reported a result.
func commitLine(r ProjectResult) string {
	if r.PlanCommit == "" || r.BlockedBy != nil {
		return ""
	}
	plan := shortSHA(r.PlanCommit)
	if r.HeadCommit == "" || r.HeadCommit == r.PlanCommit {
		return fmt.Sprintf("\n\nRan the plan made at %s.", plan)
	}
	return fmt.Sprintf("\n\nRan the plan made at %s, not the pull request's head (%s). Its result counts toward the `turnip` check of %s only.",
		plan, shortSHA(r.HeadCommit), plan)
}

func shortSHA(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}

// fencesFor picks the opening and closing code fences for a Project's
// output, wide enough that nothing inside can terminate them.
//
// A fence of N backticks is closed by a line of N or more, so content
// carrying its own fence escapes the block and everything after it renders
// as markdown — inside a comment authored by turnip, which a reader trusts
// differently from one authored by a contributor. Widening the fence past
// the longest run in the content closes that without touching the
// content: the tool's output reaches the reader exactly as the tool wrote
// it, which is the whole point of quoting it.
//
// IaC tools emit something close to a unified diff, so tagging the block
// `diff` makes GitHub color added and removed lines — which is most of
// the value of reading a plan at all (Requirement 10.5's "syntax
// highlighting"). Atlantis fences plan output the same way.
//
// A *failure* still gets a plain fence. Its body is an error message
// rather than a diff, and diff highlighting would color any line starting
// with "-" as a deletion, turning an unrelated message red. Slice 33
// considered making both fences `diff` so its annotation lines render as
// muted comments in either case, and reversed that: on success the content
// really is a diff, so the highlighting is right and a stray column-0 "-"
// is the cost of a mostly-correct choice; on failure it is wrong in
// general. The annotation stays identifiable by its text in both, which is
// the part that matters.
func fencesFor(content string, success bool) (open, close string) {
	longest := 0
	for _, line := range strings.Split(content, "\n") {
		trimmed := strings.TrimLeft(line, " \t")
		run := 0
		for run < len(trimmed) && trimmed[run] == '`' {
			run++
		}
		longest = max(longest, run)
	}

	bar := strings.Repeat("`", max(3, longest+1))
	if success {
		return bar + "diff", bar
	}
	return bar, bar
}

func statusMark(success bool) string {
	if success {
		return "✅"
	}
	return "❌"
}
