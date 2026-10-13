package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"time"
)

// Item 15: slot writes (report rows 15a DELETE, 15b POST). Nothing in this
// file sends a POST or DELETE unless -write was given, and every single write
// first prints its target and waits for a literal "yes" on stdin.
//
// Whatever the flags say, a write may only target (1) a chunk this run
// created or (2) the window starting at -delete-at, and a chunk that is
// booked (scale_team != null) or starts within 24 hours is never touched.
// A refused DELETE (or a "no") stops every further write; a slot the probe
// created and could not remove is printed as a banner and exits with 2.

const (
	writeWindowDays   = 15             // /v2/me/slots window re-read around the writes (slots live at most 2 weeks ahead)
	minLeadForWrite   = 24 * time.Hour // never touch a chunk starting sooner than this
	defaultCreateDays = 13             // the farthest dawn the intra accepts (slots open up to 2 weeks ahead)
	defaultCreateHour = 4
	chunkMinutes      = 15
)

// errSlotsLeft makes the process exit with 2 when a slot the probe created is still open.
var errSlotsLeft = errors.New("a slot created by the probe is still open — delete it on the intra (see the banner above)")

// createVariants are the parameter sets tried for POST /v2/slots, in order.
// A student cannot set user_id according to the apidoc, so A omits it; B
// adds it in case the server wants it anyway.
var createVariants = map[string]string{
	"A": "slot[begin_at], slot[end_at]",
	"B": "slot[user_id], slot[begin_at], slot[end_at]",
}

// WriteTarget identifies one chunk, or for a POST the window to create.
type WriteTarget struct {
	ID      int64     `json:"id,omitempty"`
	BeginAt time.Time `json:"begin_at"`
	EndAt   time.Time `json:"end_at"`
	Chunks  int       `json:"chunks,omitempty"` // chunks in the window this target belongs to
	Index   int       `json:"index,omitempty"`  // 1-based position in that window (deletes)
	Source  string    `json:"source"`           // "created" | "designated"
}

// WriteRecord is one write the probe considered: skipped, refused, or done.
type WriteRecord struct {
	Op        string      `json:"op"`                // "create" | "delete"
	Variant   string      `json:"variant,omitempty"` // create only: key of createVariants
	Target    WriteTarget `json:"target"`
	Confirmed bool        `json:"confirmed"`
	Response  string      `json:"response,omitempty"` // name of the saved response
	Status    int         `json:"status,omitempty"`
	Note      string      `json:"note,omitempty"` // why it was skipped or stopped
}

// WriteWindow is a window the probe set out to delete chunk by chunk.
type WriteWindow struct {
	Source  string    `json:"source"`
	Via     string    `json:"via,omitempty"` // created: where the chunk ids came from ("재조회" or "POST 응답")
	IDs     []int64   `json:"ids"`
	BeginAt time.Time `json:"begin_at"`
	EndAt   time.Time `json:"end_at"`
}

func validateWriteFlags(o options) error {
	if !o.write {
		if o.createAt != "" || o.deleteAt != "" || o.skipCreate {
			return errors.New("-create-at, -delete-at and -skip-create need -write (without it nothing is written)")
		}
		return nil
	}
	for _, s := range []string{o.createAt, o.deleteAt} {
		if s == "" {
			continue
		}
		if _, err := parseLocalTime(s, time.UTC); err != nil {
			return err
		}
	}
	if o.createMinutes < chunkMinutes || o.createMinutes%chunkMinutes != 0 {
		return fmt.Errorf("-create-minutes must be a positive multiple of %d (got %d)", chunkMinutes, o.createMinutes)
	}
	return nil
}

// parseLocalTime accepts RFC3339 or a zone-less 2026-10-26T04:00 (also with a
// space, or with seconds) read in loc.
func parseLocalTime(s string, loc *time.Location) (time.Time, error) {
	s = strings.TrimSpace(s)
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	for _, layout := range []string{"2006-01-02T15:04", "2006-01-02 15:04", "2006-01-02T15:04:05", "2006-01-02 15:04:05"} {
		if t, err := time.ParseInLocation(layout, s, loc); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("time %q: use 2026-10-26T04:00 (campus time) or RFC3339", s)
}

// createBegin is the -create-at flag, or the default: defaultCreateDays ahead at 04:00 campus time.
func createBegin(flagValue string, now time.Time, loc *time.Location) (time.Time, error) {
	if flagValue != "" {
		return parseLocalTime(flagValue, loc)
	}
	d := now.In(loc).AddDate(0, 0, defaultCreateDays)
	return time.Date(d.Year(), d.Month(), d.Day(), defaultCreateHour, 0, 0, 0, loc), nil
}

// writeGuard says why a chunk must not be deleted, or "" when it may be.
// It looks at the chunk as last read from the API, not at any flag.
func writeGuard(ch map[string]any, now time.Time) string {
	st, ok := ch["scale_team"]
	if !ok {
		return "scale_team 키가 없어 예약 여부를 알 수 없음"
	}
	if k := kindOf(st); k != "null" {
		return "예약된 청크 (scale_team=" + k + ")"
	}
	b, ok := parseTime(ch["begin_at"])
	if !ok {
		return "begin_at 을 읽을 수 없음"
	}
	if b.Before(now.Add(minLeadForWrite)) {
		return "24시간 안에 시작"
	}
	return ""
}

// designatedWindow finds the chunk beginning exactly at `at` and the free
// chunks that follow it back to back (a booked chunk or a gap ends the window).
func designatedWindow(chunks []any, at time.Time) ([]map[string]any, string) {
	sorted := chunksByBegin(chunks)
	start := -1
	for i, ch := range sorted {
		if b, ok := parseTime(ch["begin_at"]); ok && b.Equal(at) {
			start = i
			break
		}
	}
	if start < 0 {
		return nil, "시작 시각이 " + at.UTC().Format(time.RFC3339) + " 인 청크가 /v2/me/slots 에 없음"
	}
	if k := kindOf(sorted[start]["scale_team"]); k != "null" {
		return nil, "그 청크는 예약돼 있음 (scale_team=" + k + ")"
	}
	win := []map[string]any{sorted[start]}
	for i := start + 1; i < len(sorted); i++ {
		prevEnd, _ := parseTime(win[len(win)-1]["end_at"])
		b, ok := parseTime(sorted[i]["begin_at"])
		if !ok || !b.Equal(prevEnd) || kindOf(sorted[i]["scale_team"]) != "null" {
			break
		}
		win = append(win, sorted[i])
	}
	return win, ""
}

// newChunksIn lists the chunks of `after` that were not in `before` and begin inside the target window.
func newChunksIn(before, after []any, t WriteTarget) []map[string]any {
	seen := idSet(before)
	var out []any
	for _, s := range after {
		id, ok := idOf(s)
		if !ok || seen[id] {
			continue
		}
		b, ok := parseTime(get(s, "begin_at"))
		if !ok || b.Before(t.BeginAt) || !b.Before(t.EndAt) {
			continue
		}
		out = append(out, s)
	}
	return chunksByBegin(out)
}

// chunksFromResponse reads the slot objects a POST returned (an array of
// chunks or a single object); used when the re-read does not show them.
func chunksFromResponse(r *Response) []map[string]any {
	var out []any
	switch v := decodeAny(r).(type) {
	case []any:
		out = v
	case map[string]any:
		out = []any{v}
	}
	var withID []any
	for _, s := range out {
		if _, ok := idOf(s); ok {
			withID = append(withID, s)
		}
	}
	return chunksByBegin(withID)
}

func chunksByBegin(items []any) []map[string]any {
	var out []map[string]any
	for _, it := range items {
		if m := asMap(it); m != nil {
			out = append(out, m)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		bi, _ := parseTime(out[i]["begin_at"])
		bj, _ := parseTime(out[j]["begin_at"])
		return bi.Before(bj)
	})
	return out
}

func idSet(items []any) map[int64]bool {
	m := map[int64]bool{}
	for _, it := range items {
		if id, ok := idOf(it); ok {
			m[id] = true
		}
	}
	return m
}

func targetOf(ch map[string]any, source string, chunks, index int) WriteTarget {
	id, _ := idOf(ch)
	b, _ := parseTime(ch["begin_at"])
	e, _ := parseTime(ch["end_at"])
	return WriteTarget{ID: id, BeginAt: b, EndAt: e, Chunks: chunks, Index: index, Source: source}
}

// fmtWindow renders a target in campus time and UTC: "2026-10-26 04:00–04:30 KST (2026-10-25T19:00Z–19:30Z)".
func fmtWindow(t WriteTarget, loc *time.Location) string {
	b := t.BeginAt.In(loc)
	if t.EndAt.IsZero() {
		return b.Format("2006-01-02 15:04 MST") + " (" + t.BeginAt.UTC().Format("2006-01-02T15:04Z") + ")"
	}
	e := t.EndAt.In(loc)
	return fmt.Sprintf("%s–%s (%s–%s)", b.Format("2006-01-02 15:04"), e.Format("15:04 MST"),
		t.BeginAt.UTC().Format("2006-01-02T15:04Z"), t.EndAt.UTC().Format("15:04Z"))
}

func sourceLabel(source string) string {
	switch source {
	case "created":
		return "이 실행이 만든 슬롯"
	case "designated":
		return "-delete-at 로 지정한 창"
	}
	return source
}

// campusLocation is the time zone of the primary campus from /v2/me (UTC when unknown).
func (c *Capture) campusLocation() *time.Location {
	me, ok := c.object("me")
	if !ok {
		return time.UTC
	}
	campuses := asSlice(me["campus"])
	tz := ""
	primary := c.primaryCampusID()
	for _, cp := range campuses {
		if id, ok := idOf(cp); ok && id == primary {
			tz = asString(get(cp, "time_zone"))
		}
	}
	if tz == "" && len(campuses) > 0 {
		tz = asString(get(campuses[0], "time_zone"))
	}
	if tz != "" {
		if loc, err := time.LoadLocation(tz); err == nil {
			return loc
		}
	}
	return time.UTC
}

var stdinReader = bufio.NewReader(os.Stdin)

// stdinConfirm prints the target and proceeds only on a literal "yes".
func stdinConfirm(prompt string) bool {
	fmt.Printf("\n%s\n진행하려면 yes 를 입력하고 Enter (그 외는 건너뜀): ", prompt)
	line, err := stdinReader.ReadString('\n')
	if err != nil && line == "" {
		fmt.Println()
		return false
	}
	return strings.TrimSpace(line) == "yes"
}

// ---------------------------------------------------------------- collection

// fetchSlots re-reads the chunks of the write window and stores them under name.
// ok is false when the API did not answer 200 (the response is still saved).
func (c *client) fetchSlots(ctx context.Context, capt *Capture, name string, now time.Time) (items []any, ok bool, err error) {
	q := url.Values{"range[begin_at]": {now.Format(time.RFC3339) + "," + now.Add(writeWindowDays*24*time.Hour).Format(time.RFC3339)}}
	r, err := c.getPaged(ctx, name, "/v2/me/slots", q)
	if err != nil {
		return nil, false, err
	}
	capt.Responses[name] = r
	items, ok = capt.array(name)
	return items, ok, nil
}

func collectWrites(ctx context.Context, c *client, capt *Capture, o options, now time.Time) error {
	if !o.write {
		return nil
	}
	capt.WriteMode = true
	loc := capt.campusLocation()
	confirm := o.confirm
	if confirm == nil {
		confirm = stdinConfirm
	}
	fmt.Println("Slot writes (item 15) — nothing is sent before you type yes:")
	before, ok, err := c.fetchSlots(ctx, capt, "slots_before", now)
	if err != nil {
		return err
	}
	if !ok {
		fmt.Println("  slots_before did not return 200 — no write without a baseline")
		return nil
	}
	stopped := false
	var leftFromLoop []map[string]any
	if !o.skipCreate {
		created, via, err := runCreate(ctx, c, capt, o, now, loc, confirm, before)
		if err != nil {
			return err
		}
		if len(created) > 0 {
			leftFromLoop, stopped = deleteWindow(ctx, c, capt, now, loc, confirm, created, "created", via)
		}
	}
	if !stopped && o.deleteAt != "" {
		at, err := parseLocalTime(o.deleteAt, loc)
		if err != nil {
			return err
		}
		if err := runDesignated(ctx, c, capt, now, loc, confirm, at); err != nil {
			return err
		}
	}
	after, ok, err := c.fetchSlots(ctx, capt, "slots_after", now)
	if err != nil {
		return err
	}
	// Anything that exists now and did not before is something this run created and failed to remove.
	if ok {
		seen := idSet(before)
		for _, s := range after {
			if id, ok := idOf(s); ok && !seen[id] {
				capt.LeftSlots = append(capt.LeftSlots, targetOf(asMap(s), "created", 0, 0))
			}
		}
	} else {
		for _, ch := range leftFromLoop {
			capt.LeftSlots = append(capt.LeftSlots, targetOf(ch, "created", 0, 0))
		}
	}
	return nil
}

// runCreate tries POST /v2/slots with variant A, then B when A is refused.
// It returns the chunks that now exist for the target window (to delete) and
// where their ids came from: the re-read of /v2/me/slots, or the POST body.
func runCreate(ctx context.Context, c *client, capt *Capture, o options, now time.Time, loc *time.Location, confirm func(string) bool, before []any) ([]map[string]any, string, error) {
	begin, err := createBegin(o.createAt, now, loc)
	if err != nil {
		return nil, "", err
	}
	minutes := o.createMinutes
	target := WriteTarget{BeginAt: begin.UTC(), EndAt: begin.Add(time.Duration(minutes) * time.Minute).UTC(),
		Chunks: minutes / chunkMinutes, Source: "created"}
	if target.BeginAt.Before(now.Add(minLeadForWrite)) {
		capt.Writes = append(capt.Writes, WriteRecord{Op: "create", Target: target, Note: "가드: 24시간 안에 시작하는 시각이라 만들지 않음"})
		fmt.Println("  create: the target starts within 24 h — not creating")
		return nil, "", nil
	}
	meID, _ := capt.myID()
	variants := []string{"A"}
	if meID != 0 {
		variants = append(variants, "B")
	}
	for _, v := range variants {
		form := url.Values{"slot[begin_at]": {target.BeginAt.Format(time.RFC3339)}, "slot[end_at]": {target.EndAt.Format(time.RFC3339)}}
		if v == "B" {
			form.Set("slot[user_id]", fmt.Sprint(meID))
		}
		rec := WriteRecord{Op: "create", Variant: v, Target: target}
		if !confirm(fmt.Sprintf("[쓰기] POST /v2/slots  %s, %d분 = 청크 %d개, 시도 %s (%s)", fmtWindow(target, loc), minutes, target.Chunks, v, createVariants[v])) {
			rec.Note = "확인 입력이 yes 가 아니라 건너뜀"
			capt.Writes = append(capt.Writes, rec)
			return nil, "", nil
		}
		rec.Confirmed = true
		r, err := c.do(ctx, "slot_create_"+strings.ToLower(v), http.MethodPost, "/v2/slots", form)
		if err != nil {
			rec.Note = "전송 실패: " + err.Error() + " — 만들어졌는지 알 수 없어 중단 (slots_after 와의 차이로 확인)"
			capt.Writes = append(capt.Writes, rec)
			return nil, "", nil
		}
		capt.Responses[r.Name] = r
		rec.Response, rec.Status = r.Name, r.Status
		capt.Writes = append(capt.Writes, rec)
		if r.Status/100 != 2 {
			fmt.Printf("  create %s: %d — %s\n", v, r.Status, truncate(strings.TrimSpace(string(r.Body)), 200))
			continue
		}
		created, _, err := c.fetchSlots(ctx, capt, "slots_created", now)
		if err != nil {
			return nil, "", err
		}
		if chunks := newChunksIn(before, created, target); len(chunks) > 0 {
			return chunks, "재조회(/v2/me/slots)", nil
		}
		return chunksFromResponse(r), "POST 응답", nil
	}
	return nil, "", nil
}

func runDesignated(ctx context.Context, c *client, capt *Capture, now time.Time, loc *time.Location, confirm func(string) bool, at time.Time) error {
	chunks, ok, err := c.fetchSlots(ctx, capt, "slots_designated", now)
	if err != nil {
		return err
	}
	target := WriteTarget{BeginAt: at.UTC(), Source: "designated"}
	if !ok {
		capt.Writes = append(capt.Writes, WriteRecord{Op: "delete", Target: target, Note: "대상 없음: /v2/me/slots 재조회가 200 이 아님"})
		return nil
	}
	win, reason := designatedWindow(chunks, at)
	if reason != "" {
		capt.Writes = append(capt.Writes, WriteRecord{Op: "delete", Target: target, Note: "대상 없음: " + reason})
		fmt.Println("  designated window: " + reason)
		return nil
	}
	deleteWindow(ctx, c, capt, now, loc, confirm, win, "designated", "")
	return nil
}

// deleteWindow deletes the chunks of one window one at a time, each after a
// yes. After the first successful delete it re-reads the slots to learn
// whether the rest of the window survived (one chunk or the whole window?).
// It returns the chunks still standing when it stopped, and whether it
// stopped early (a refusal, a no, the guard, a transport error), after which
// no further write may happen in this run.
func deleteWindow(ctx context.Context, c *client, capt *Capture, now time.Time, loc *time.Location, confirm func(string) bool, chunks []map[string]any, source, via string) (left []map[string]any, stopped bool) {
	n := len(chunks)
	win := WriteWindow{Source: source, Via: via}
	for _, ch := range chunks {
		id, _ := idOf(ch)
		win.IDs = append(win.IDs, id)
	}
	win.BeginAt, _ = parseTime(chunks[0]["begin_at"])
	win.EndAt, _ = parseTime(chunks[n-1]["end_at"])
	capt.Windows = append(capt.Windows, win)

	for i := 0; i < len(chunks); i++ {
		ch := chunks[i]
		t := targetOf(ch, source, n, i+1)
		rec := WriteRecord{Op: "delete", Target: t}
		if reason := writeGuard(ch, time.Now()); reason != "" {
			rec.Note = "가드: " + reason
			capt.Writes = append(capt.Writes, rec)
			fmt.Printf("  delete %d: refused by the guard (%s)\n", t.ID, reason)
			return chunks[i:], true
		}
		if !confirm(fmt.Sprintf("[쓰기] DELETE /v2/slots/%d  청크 %d/%d  %s  (%s)", t.ID, i+1, n, fmtWindow(t, loc), sourceLabel(source))) {
			rec.Note = "확인 입력이 yes 가 아니라 중단"
			capt.Writes = append(capt.Writes, rec)
			return chunks[i:], true
		}
		rec.Confirmed = true
		r, err := c.do(ctx, fmt.Sprintf("slot_delete_%d", t.ID), http.MethodDelete, fmt.Sprintf("/v2/slots/%d", t.ID), nil)
		if err != nil {
			rec.Note = "전송 실패: " + err.Error()
			capt.Writes = append(capt.Writes, rec)
			return chunks[i:], true
		}
		capt.Responses[r.Name] = r
		rec.Response, rec.Status = r.Name, r.Status
		capt.Writes = append(capt.Writes, rec)
		if r.Status/100 != 2 {
			fmt.Printf("  delete %d: %d — %s\n", t.ID, r.Status, truncate(strings.TrimSpace(string(r.Body)), 200))
			return chunks[i:], true
		}
		if i == 0 && n > 1 {
			mid, ok, err := c.fetchSlots(ctx, capt, "slots_mid_"+source, now)
			if err != nil {
				return chunks[1:], true
			}
			if ok {
				rest := presentChunks(mid, chunks[1:])
				if len(rest) == 0 {
					fmt.Println("  the rest of the window went with the first chunk")
					return nil, false
				}
				chunks = append([]map[string]any{ch}, rest...)
			}
		}
	}
	return nil, false
}

// presentChunks returns the entries of want (as freshly read in items) that still exist.
func presentChunks(items []any, want []map[string]any) []map[string]any {
	fresh := map[int64]map[string]any{}
	for _, it := range items {
		if id, ok := idOf(it); ok {
			fresh[id] = asMap(it)
		}
	}
	var out []map[string]any
	for _, w := range want {
		if id, ok := idOf(w); ok && fresh[id] != nil {
			out = append(out, fresh[id])
		}
	}
	return out
}

// reportLeftSlots prints the banner for slots the probe created but could not delete.
func reportLeftSlots(capt *Capture) error {
	if len(capt.LeftSlots) == 0 {
		return nil
	}
	loc := capt.campusLocation()
	bar := strings.Repeat("!", 72)
	fmt.Println()
	fmt.Println(bar)
	fmt.Println("!!! 프로브가 만든 슬롯이 남아 있습니다. 인트라에서 직접 지우세요:")
	for _, l := range capt.LeftSlots {
		fmt.Printf("!!!   %s  id %d\n", fmtWindow(l, loc), l.ID)
	}
	fmt.Println(bar)
	return errSlotsLeft
}

// ---------------------------------------------------------------- checks

func (c *Capture) writeRecords(op string) []WriteRecord {
	var out []WriteRecord
	for _, w := range c.Writes {
		if w.Op == op {
			out = append(out, w)
		}
	}
	return out
}

func (c *Capture) window(source string) *WriteWindow {
	for i := range c.Windows {
		if c.Windows[i].Source == source {
			return &c.Windows[i]
		}
	}
	return nil
}

func chunkLabel(s any, loc *time.Location) string {
	id, _ := idOf(s)
	b, _ := parseTime(get(s, "begin_at"))
	return fmt.Sprintf("id %d %s", id, b.In(loc).Format("01-02 15:04 MST"))
}

func checkSlotDelete(c *Capture) Finding {
	f := Finding{ID: 15, Sub: "a", Title: "DELETE /v2/slots/:id 가 학생 토큰으로 되는지 (슬롯 닫기)"}
	if !c.WriteMode {
		f.Verdict = VerdictUnknown
		f.Summary = "쓰기 비활성 (-write 없음) — 시도하지 않았다"
		return f
	}
	loc := c.campusLocation()
	after, hasAfter := c.array("slots_after")
	afterIDs := idSet(after)
	attempted, done, refused := 0, 0, 0
	for _, r := range c.writeRecords("delete") {
		if r.Target.ID == 0 {
			f.Details = append(f.Details, "지정 창 "+fmtWindow(r.Target, loc)+": "+r.Note)
			continue
		}
		label := fmt.Sprintf("DELETE /v2/slots/%d (청크 %d/%d, %s, %s)", r.Target.ID, r.Target.Index, r.Target.Chunks, fmtWindow(r.Target, loc), sourceLabel(r.Target.Source))
		switch {
		case !r.Confirmed:
			f.Details = append(f.Details, label+": 보내지 않음 — "+r.Note)
		case r.Status == 0:
			attempted++
			refused++
			f.Details = append(f.Details, label+": "+r.Note)
		case r.Status/100 != 2:
			attempted++
			refused++
			f.Details = append(f.Details, fmt.Sprintf("%s: status %d — %s", label, r.Status, c.bodySnippet(r.Response)))
		case hasAfter && afterIDs[r.Target.ID]:
			attempted++
			refused++
			f.Details = append(f.Details, fmt.Sprintf("%s: %d 인데 재조회에 아직 있다", label, r.Status))
		default:
			attempted++
			done++
			line := fmt.Sprintf("%s: %d", label, r.Status)
			if b := c.bodySnippet(r.Response); b != "" {
				line += " (본문: " + b + ")"
			} else {
				line += " (본문 없음)"
			}
			if hasAfter {
				line += ", 재조회에서 사라짐"
			}
			f.Details = append(f.Details, line)
		}
	}
	// One chunk or the whole window?
	for _, w := range c.Windows {
		if len(w.IDs) < 2 {
			f.Details = append(f.Details, fmt.Sprintf("%s: 청크 1개짜리 창이라 '하나를 지우면 나머지가 남는지'는 판정 불가", sourceLabel(w.Source)))
			continue
		}
		mid, ok := c.array("slots_mid_" + w.Source)
		if !ok {
			continue
		}
		midIDs := idSet(mid)
		rest := 0
		for _, id := range w.IDs[1:] {
			if midIDs[id] {
				rest++
			}
		}
		if rest == 0 {
			f.Details = append(f.Details, fmt.Sprintf("%s (%d청크 창): 청크 1개를 지우자 나머지 %d개도 사라졌다 → 삭제는 창 단위", sourceLabel(w.Source), len(w.IDs), len(w.IDs)-1))
		} else {
			f.Details = append(f.Details, fmt.Sprintf("%s (%d청크 창): 청크 1개를 지운 뒤 나머지 %d개 중 %d개가 남았다 → 삭제는 청크 단위 (창 전부를 닫으려면 %d번)", sourceLabel(w.Source), len(w.IDs), len(w.IDs)-1, rest, len(w.IDs)))
		}
	}
	if before, ok := c.array("slots_before"); ok && hasAfter {
		beforeIDs := idSet(before)
		var gone, added []string
		for _, s := range before {
			if id, ok := idOf(s); ok && !afterIDs[id] {
				gone = append(gone, chunkLabel(s, loc))
			}
		}
		for _, s := range after {
			if id, ok := idOf(s); ok && !beforeIDs[id] {
				added = append(added, chunkLabel(s, loc))
			}
		}
		f.Details = append(f.Details, fmt.Sprintf("전후 차이 (/v2/me/slots, 앞 %d일): 처음 %d개 → 끝 %d개; 사라진 청크 %d개 [%s]; 새로 생긴 청크 %d개 [%s]",
			writeWindowDays, len(before), len(after), len(gone), strings.Join(gone, ", "), len(added), strings.Join(added, ", ")))
	}
	for _, l := range c.LeftSlots {
		f.Details = append(f.Details, fmt.Sprintf("!!! 남은 슬롯 (프로브가 만들었으나 지우지 못함): %s id %d — 인트라에서 직접 지울 것", fmtWindow(l, loc), l.ID))
	}
	switch {
	case attempted == 0:
		f.Verdict = VerdictUnknown
		f.Summary = "삭제를 시도하지 않았다 (대상이 없었거나 yes 를 치지 않음)"
	case refused == 0:
		f.Verdict = VerdictOK
		f.Summary = fmt.Sprintf("학생 토큰으로 지울 수 있다 — %d개 모두 2xx, 재조회에서 사라짐", done)
	default:
		f.Verdict = VerdictDiffers
		f.Summary = fmt.Sprintf("삭제 %d개 중 %d개가 거부되거나 반영되지 않았다", attempted, refused)
	}
	if len(c.LeftSlots) > 0 {
		f.Summary += " — !!! 프로브가 만든 슬롯이 남아 있다, 인트라에서 지울 것"
	}
	return f
}

// describeCreateResponse says what a 2xx POST returned: an array of N chunks or one object.
func describeCreateResponse(r *Response) string {
	v := decodeAny(r)
	var items []any
	switch t := v.(type) {
	case []any:
		items = t
	case map[string]any:
		return fmt.Sprintf("객체 하나 (id %v; 키: %s)", t["id"], keyList(t))
	default:
		if r == nil || len(strings.TrimSpace(string(r.Body))) == 0 {
			return "본문 없음"
		}
		return "객체도 배열도 아님: " + truncate(strings.TrimSpace(string(r.Body)), 200)
	}
	var ids []string
	lengths := map[int]int{}
	for _, it := range items {
		if id, ok := idOf(it); ok {
			ids = append(ids, fmt.Sprint(id))
		}
		b, ok1 := parseTime(get(it, "begin_at"))
		e, ok2 := parseTime(get(it, "end_at"))
		if ok1 && ok2 {
			lengths[int(e.Sub(b).Minutes())]++
		}
	}
	var ls []string
	for _, k := range sortedInts(lengths) {
		ls = append(ls, fmt.Sprintf("%d분×%d", k, lengths[k]))
	}
	return fmt.Sprintf("배열 %d개 (id %s; 길이 %s; 키: %s)", len(items), strings.Join(ids, ", "), strings.Join(ls, " "), keyList(items))
}

func checkSlotCreate(c *Capture) Finding {
	f := Finding{ID: 15, Sub: "b", Title: "POST /v2/slots 가 학생 토큰으로 되는지 (일회용 슬롯 만들기)"}
	if !c.WriteMode {
		f.Verdict = VerdictUnknown
		f.Summary = "쓰기 비활성 (-write 없음) — 시도하지 않았다"
		return f
	}
	loc := c.campusLocation()
	recs := c.writeRecords("create")
	attempted, okVariant := 0, ""
	var refusals []string
	for _, r := range recs {
		head := fmt.Sprintf("POST /v2/slots %s, 청크 %d개", fmtWindow(r.Target, loc), r.Target.Chunks)
		if r.Variant != "" {
			head += fmt.Sprintf(", 시도 %s (%s)", r.Variant, createVariants[r.Variant])
		}
		switch {
		case !r.Confirmed:
			f.Details = append(f.Details, head+": 보내지 않음 — "+r.Note)
		case r.Status == 0:
			attempted++
			refusals = append(refusals, "시도 "+r.Variant+" 전송 실패")
			f.Details = append(f.Details, head+": "+r.Note)
		case r.Status/100 != 2:
			attempted++
			refusals = append(refusals, fmt.Sprintf("시도 %s %d", r.Variant, r.Status))
			f.Details = append(f.Details, fmt.Sprintf("%s: status %d — %s", head, r.Status, c.bodySnippet(r.Response)))
		default:
			attempted++
			okVariant = r.Variant
			f.Details = append(f.Details, fmt.Sprintf("%s: %d, 응답 %s", head, r.Status, describeCreateResponse(c.Responses[r.Response])))
		}
	}
	if len(recs) == 0 {
		f.Details = append(f.Details, "POST 를 고려하지 않았다 (-skip-create, 또는 slots_before 가 200 이 아님)")
	}
	w := c.window("created")
	if w != nil {
		via := w.Via
		if via == "" {
			via = "재조회(/v2/me/slots)"
		}
		f.Details = append(f.Details, fmt.Sprintf("%s에서 새 청크 %d개: %s", via, len(w.IDs), fmtWindow(WriteTarget{BeginAt: w.BeginAt, EndAt: w.EndAt}, loc)))
	} else if okVariant != "" {
		f.Details = append(f.Details, "2xx 였지만 재조회에서도 응답에서도 새 청크를 찾지 못했다")
	}
	switch {
	case attempted == 0:
		f.Verdict = VerdictUnknown
		f.Summary = "만들기를 시도하지 않았다"
	case okVariant != "" && w != nil:
		f.Verdict = VerdictOK
		f.Summary = fmt.Sprintf("학생 토큰으로 만들 수 있다 — 통한 조합: 시도 %s (%s), 응답은 상세 참고", okVariant, createVariants[okVariant])
	case okVariant != "":
		f.Verdict = VerdictDiffers
		f.Summary = fmt.Sprintf("시도 %s 가 2xx 였지만 새 청크가 보이지 않는다", okVariant)
	default:
		f.Verdict = VerdictDiffers
		f.Summary = "거부됨: " + strings.Join(refusals, ", ")
	}
	return f
}
