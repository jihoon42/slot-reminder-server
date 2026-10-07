package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	openapi_types "github.com/oapi-codegen/runtime/types"

	"github.com/jihoon42/slot-reminder-server/internal/apigen"
	"github.com/jihoon42/slot-reminder-server/internal/dbgen"
)

// Timetables (weekly sets), items (courses / shifts) and their cells. The
// overlap rule lives in the database (EXCLUDE constraint, data-model.md
// §3.3); the API only translates its violation into 409 overlap.

const (
	maxTitleLen    = 200
	maxNameLen     = 100
	maxLocationLen = 200
	maxMemoLen     = 2000
	maxCells       = 14
	pgExclusion    = "23P01" // exclusion_violation
)

var colorPattern = regexp.MustCompile(`^#[0-9A-Fa-f]{6}$`)

var errNotFound = &HTTPError{Status: http.StatusNotFound, Code: CodeNotFound, Message: "not found"}

// ---------------------------------------------------------------- timetables

func (h *handlers) ListTimetables(ctx context.Context, _ apigen.ListTimetablesRequestObject) (apigen.ListTimetablesResponseObject, error) {
	p, _ := principalFrom(ctx)
	q, err := h.queries()
	if err != nil {
		return nil, err
	}
	rows, err := q.ListTimetables(ctx, p.UserID)
	if err != nil {
		return nil, fmt.Errorf("list timetables: %w", err)
	}
	items, err := h.itemsByTimetable(ctx, q, p.UserID)
	if err != nil {
		return nil, err
	}
	out := make(apigen.ListTimetables200JSONResponse, 0, len(rows))
	for _, t := range rows {
		out = append(out, timetableResponse(t, items[t.ID]))
	}
	return out, nil
}

func (h *handlers) CreateTimetable(ctx context.Context, req apigen.CreateTimetableRequestObject) (apigen.CreateTimetableResponseObject, error) {
	p, _ := principalFrom(ctx)
	q, err := h.queries()
	if err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, badRequest("body is required", nil)
	}
	name, from, to, err := timetableInput(*req.Body)
	if err != nil {
		return nil, err
	}
	row, err := q.CreateTimetable(ctx, dbgen.CreateTimetableParams{UserID: p.UserID, Name: name, ValidFrom: from, ValidTo: to})
	if err != nil {
		return nil, fmt.Errorf("create timetable: %w", err)
	}
	return apigen.CreateTimetable201JSONResponse(timetableResponse(row, nil)), nil
}

func (h *handlers) GetTimetable(ctx context.Context, req apigen.GetTimetableRequestObject) (apigen.GetTimetableResponseObject, error) {
	p, _ := principalFrom(ctx)
	q, err := h.queries()
	if err != nil {
		return nil, err
	}
	row, err := q.GetTimetable(ctx, dbgen.GetTimetableParams{ID: req.TimetableId, UserID: p.UserID})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get timetable: %w", err)
	}
	items, err := h.itemsByTimetable(ctx, q, p.UserID)
	if err != nil {
		return nil, err
	}
	return apigen.GetTimetable200JSONResponse(timetableResponse(row, items[row.ID])), nil
}

func (h *handlers) UpdateTimetable(ctx context.Context, req apigen.UpdateTimetableRequestObject) (apigen.UpdateTimetableResponseObject, error) {
	p, _ := principalFrom(ctx)
	q, err := h.queries()
	if err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, badRequest("body is required", nil)
	}
	name, from, to, err := timetableInput(*req.Body)
	if err != nil {
		return nil, err
	}
	row, err := q.UpdateTimetable(ctx, dbgen.UpdateTimetableParams{ID: req.TimetableId, UserID: p.UserID, Name: name, ValidFrom: from, ValidTo: to})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("update timetable: %w", err)
	}
	items, err := h.itemsByTimetable(ctx, q, p.UserID)
	if err != nil {
		return nil, err
	}
	return apigen.UpdateTimetable200JSONResponse(timetableResponse(row, items[row.ID])), nil
}

func (h *handlers) DeleteTimetable(ctx context.Context, req apigen.DeleteTimetableRequestObject) (apigen.DeleteTimetableResponseObject, error) {
	p, _ := principalFrom(ctx)
	q, err := h.queries()
	if err != nil {
		return nil, err
	}
	n, err := q.DeleteTimetable(ctx, dbgen.DeleteTimetableParams{ID: req.TimetableId, UserID: p.UserID})
	if err != nil {
		return nil, fmt.Errorf("delete timetable: %w", err)
	}
	if n == 0 {
		return nil, errNotFound
	}
	return apigen.DeleteTimetable204Response{}, nil
}

// timetableInput validates a TimetableInput (used for create and PATCH,
// which replaces all three fields — they are all required by the spec).
func timetableInput(in apigen.TimetableInput) (name string, from, to time.Time, err error) {
	details := map[string]any{}
	name = strings.TrimSpace(in.Name)
	if name == "" || runeLen(name) > maxNameLen {
		details["name"] = fmt.Sprintf("must be 1 to %d characters", maxNameLen)
	}
	from, to = in.ValidFrom.Time, in.ValidTo.Time
	if from.IsZero() || to.IsZero() {
		details["valid_from"] = "valid_from and valid_to are required (YYYY-MM-DD)"
	} else if to.Before(from) {
		details["valid_to"] = "must not be before valid_from"
	}
	if len(details) > 0 {
		return "", from, to, badRequest("invalid timetable", details)
	}
	return name, from, to, nil
}

func timetableResponse(t dbgen.Timetable, items []apigen.TimetableItem) apigen.Timetable {
	if items == nil {
		items = []apigen.TimetableItem{}
	}
	return apigen.Timetable{Id: t.ID, Name: t.Name, ValidFrom: openapi_types.Date{Time: t.ValidFrom}, ValidTo: openapi_types.Date{Time: t.ValidTo},
		Items: items, CreatedAt: utc(t.CreatedAt), UpdatedAt: utc(t.UpdatedAt)}
}

// itemsByTimetable loads every item and cell of the user and groups them.
func (h *handlers) itemsByTimetable(ctx context.Context, q *dbgen.Queries, userID int64) (map[int64][]apigen.TimetableItem, error) {
	items, err := q.ListTimetableItems(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("list items: %w", err)
	}
	cells, err := q.ListTimetableCells(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("list cells: %w", err)
	}
	byItem := map[int64][]apigen.TimetableCell{}
	for _, c := range cells {
		byItem[c.ItemID] = append(byItem[c.ItemID], cellResponse(c))
	}
	out := map[int64][]apigen.TimetableItem{}
	for _, it := range items {
		out[it.TimetableID] = append(out[it.TimetableID], itemResponse(it, byItem[it.ID]))
	}
	return out, nil
}

// ---------------------------------------------------------------- items

func (h *handlers) CreateTimetableItem(ctx context.Context, req apigen.CreateTimetableItemRequestObject) (apigen.CreateTimetableItemResponseObject, error) {
	p, _ := principalFrom(ctx)
	if err := h.needTx(); err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, badRequest("body is required", nil)
	}
	in, err := itemInput(*req.Body)
	if err != nil {
		return nil, err
	}
	var out apigen.TimetableItem
	err = h.tx.Tx(ctx, func(tx pgx.Tx) error {
		q := h.q.WithTx(tx)
		if _, err := q.GetTimetable(ctx, dbgen.GetTimetableParams{ID: req.TimetableId, UserID: p.UserID}); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return errNotFound
			}
			return fmt.Errorf("get timetable: %w", err)
		}
		item, err := q.CreateTimetableItem(ctx, dbgen.CreateTimetableItemParams{TimetableID: req.TimetableId, Title: in.title, Color: in.color, Location: in.location, Memo: in.memo})
		if err != nil {
			return fmt.Errorf("create item: %w", err)
		}
		cells, err := insertCells(ctx, q, item, in.cells)
		if err != nil {
			return err
		}
		out = itemResponse(item, cells)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return apigen.CreateTimetableItem201JSONResponse(out), nil
}

func (h *handlers) ReplaceTimetableItem(ctx context.Context, req apigen.ReplaceTimetableItemRequestObject) (apigen.ReplaceTimetableItemResponseObject, error) {
	p, _ := principalFrom(ctx)
	if err := h.needTx(); err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, badRequest("body is required", nil)
	}
	in, err := itemInput(*req.Body)
	if err != nil {
		return nil, err
	}
	var out apigen.TimetableItem
	err = h.tx.Tx(ctx, func(tx pgx.Tx) error {
		q := h.q.WithTx(tx)
		item, err := q.UpdateTimetableItem(ctx, dbgen.UpdateTimetableItemParams{ID: req.ItemId, TimetableID: req.TimetableId, UserID: p.UserID,
			Title: in.title, Color: in.color, Location: in.location, Memo: in.memo})
		if errors.Is(err, pgx.ErrNoRows) {
			return errNotFound
		}
		if err != nil {
			return fmt.Errorf("update item: %w", err)
		}
		// Cells are replaced wholesale so a moved cell never collides with
		// its own old position.
		if err := q.DeleteItemCells(ctx, item.ID); err != nil {
			return fmt.Errorf("delete cells: %w", err)
		}
		cells, err := insertCells(ctx, q, item, in.cells)
		if err != nil {
			return err
		}
		out = itemResponse(item, cells)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return apigen.ReplaceTimetableItem200JSONResponse(out), nil
}

func (h *handlers) DeleteTimetableItem(ctx context.Context, req apigen.DeleteTimetableItemRequestObject) (apigen.DeleteTimetableItemResponseObject, error) {
	p, _ := principalFrom(ctx)
	q, err := h.queries()
	if err != nil {
		return nil, err
	}
	n, err := q.DeleteTimetableItem(ctx, dbgen.DeleteTimetableItemParams{ID: req.ItemId, TimetableID: req.TimetableId, UserID: p.UserID})
	if err != nil {
		return nil, fmt.Errorf("delete item: %w", err)
	}
	if n == 0 {
		return nil, errNotFound
	}
	return apigen.DeleteTimetableItem204Response{}, nil
}

func (h *handlers) needTx() error {
	if h.q == nil || h.tx == nil {
		return errNoDatabase
	}
	return nil
}

// insertCells writes an item's cells in the canonical order and maps the
// overlap constraint to 409.
func insertCells(ctx context.Context, q *dbgen.Queries, item dbgen.TimetableItem, cells []dbgen.InsertItemCellParams) ([]apigen.TimetableCell, error) {
	out := make([]apigen.TimetableCell, 0, len(cells))
	for _, c := range cells {
		c.ItemID, c.TimetableID = item.ID, item.TimetableID
		row, err := q.InsertItemCell(ctx, c)
		if err != nil {
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == pgExclusion {
				return nil, &HTTPError{Status: http.StatusConflict, Code: CodeOverlap,
					Message: "a cell overlaps another cell of this timetable",
					Details: map[string]any{"weekday": c.Weekday, "start_minute": c.StartMinute, "end_minute": c.EndMinute}}
			}
			return nil, fmt.Errorf("insert cell: %w", err)
		}
		out = append(out, cellResponse(row))
	}
	return out, nil
}

type itemFields struct {
	title                 string
	color, location, memo *string
	cells                 []dbgen.InsertItemCellParams
}

// itemInput validates a TimetableItemInput. Cells are sorted by weekday and
// start so the stored order is canonical; overlaps between them are left to
// the database, which reports them the same way as overlaps with other items.
func itemInput(in apigen.TimetableItemInput) (itemFields, error) {
	var f itemFields
	details := map[string]any{}
	f.title = strings.TrimSpace(in.Title)
	if f.title == "" || runeLen(f.title) > maxTitleLen {
		details["title"] = fmt.Sprintf("must be 1 to %d characters", maxTitleLen)
	}
	f.color = colorField(in.Color, details, "color")
	f.location = boundedField(in.Location, maxLocationLen, details, "location")
	f.memo = boundedField(in.Memo, maxMemoLen, details, "memo")
	if len(in.Times) == 0 || len(in.Times) > maxCells {
		details["times"] = fmt.Sprintf("must have 1 to %d cells", maxCells)
	}
	for i, c := range in.Times {
		switch {
		case c.Weekday < 1 || c.Weekday > 7:
			details[fmt.Sprintf("times[%d].weekday", i)] = "must be 1 (Monday) to 7 (Sunday)"
		case c.StartMinute < 0 || c.StartMinute > 1439 || c.EndMinute < 1 || c.EndMinute > 1440:
			details[fmt.Sprintf("times[%d]", i)] = "start_minute must be 0..1439 and end_minute 1..1440"
		case c.StartMinute >= c.EndMinute:
			details[fmt.Sprintf("times[%d]", i)] = "end_minute must be greater than start_minute"
		}
		f.cells = append(f.cells, dbgen.InsertItemCellParams{Weekday: int16(c.Weekday), StartMinute: int16(c.StartMinute), EndMinute: int16(c.EndMinute),
			Location: boundedField(c.Location, maxLocationLen, details, fmt.Sprintf("times[%d].location", i))})
	}
	if len(details) > 0 {
		return f, badRequest("invalid item", details)
	}
	sort.SliceStable(f.cells, func(i, j int) bool {
		if f.cells[i].Weekday != f.cells[j].Weekday {
			return f.cells[i].Weekday < f.cells[j].Weekday
		}
		return f.cells[i].StartMinute < f.cells[j].StartMinute
	})
	return f, nil
}

func itemResponse(it dbgen.TimetableItem, cells []apigen.TimetableCell) apigen.TimetableItem {
	if cells == nil {
		cells = []apigen.TimetableCell{}
	}
	return apigen.TimetableItem{Id: it.ID, TimetableId: it.TimetableID, Title: it.Title, Color: it.Color, Location: it.Location, Memo: it.Memo, Times: cells}
}

func cellResponse(c dbgen.TimetableItemTime) apigen.TimetableCell {
	return apigen.TimetableCell{Id: c.ID, Weekday: int(c.Weekday), StartMinute: int(c.StartMinute), EndMinute: int(c.EndMinute), Location: c.Location}
}

// ---------------------------------------------------------------- field helpers

// colorField accepts null or "#RRGGBB".
func colorField(v *string, details map[string]any, name string) *string {
	v = trimmed(v)
	if v != nil && !colorPattern.MatchString(*v) {
		details[name] = "must look like #RRGGBB"
		return nil
	}
	return v
}

// boundedField accepts null or a non-blank string up to max characters.
func boundedField(v *string, max int, details map[string]any, name string) *string {
	v = trimmed(v)
	if v != nil && runeLen(*v) > max {
		details[name] = fmt.Sprintf("at most %d characters", max)
		return nil
	}
	return v
}

// runeLen is the length every string limit is checked against: characters
// (Unicode code points, as the spec's maxLength and the apps count), not
// UTF-8 bytes. Counting bytes refused 한글 titles from 67 characters on.
func runeLen(s string) int { return utf8.RuneCountInString(s) }

// zone loads the principal's time zone (validated at login; UTC if it ever
// fails to load).
func (h *handlers) zone(name string) *time.Location {
	h.zonesMu.Lock()
	defer h.zonesMu.Unlock()
	if h.zones == nil {
		h.zones = map[string]*time.Location{}
	}
	if loc, ok := h.zones[name]; ok {
		return loc
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		h.log.Warn("unknown time zone on a user; using UTC", "timezone", name)
		loc = time.UTC
	}
	h.zones[name] = loc
	return loc
}
