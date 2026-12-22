package domain

import (
	"slices"
	"sort"
	"strings"
	"time"

	"zenvosoft.com/engineering-change-order-system/internal/platform/audit"
	"zenvosoft.com/engineering-change-order-system/internal/platform/fault"
	"zenvosoft.com/engineering-change-order-system/internal/platform/store"
)

// ItemRow is an item in a list.
type ItemRow struct {
	Item    Item
	Current Revision // ID zero when nothing is in force
	Next    Revision // released, but not in force yet
	Open    Change   // change order in work
}

// State names what a person may do with the item now.
func (r ItemRow) State() string {
	switch {
	case r.Item.ObsoleteAt(time.Now()):
		return "Obsolete"
	case r.Current.ID != 0:
		return "Released"
	}
	return "Not released"
}

func (s *Service) itemRow(tx *store.Tx, i Item, t time.Time) ItemRow {
	row := ItemRow{Item: i}
	revs := s.revs(tx, i.ID)
	row.Current, _ = current(revs, t)
	if n := len(revs); n > 0 && revs[n-1].EffectiveFrom.After(t) {
		row.Next = revs[n-1]
	}
	row.Open, _ = s.openChange(tx, i.ID)
	return row
}

// Items lists items by number. state filters by released, new, work or
// obsolete.
func (s *Service) Items(search, kind, state string) ([]ItemRow, error) {
	search = strings.ToLower(strings.TrimSpace(search))
	var out []ItemRow
	err := s.db.View(func(tx *store.Tx) error {
		now := s.now()
		for _, i := range s.items.List(tx, func(i Item) bool {
			return (kind == "" || i.Kind == kind) && strings.Contains(strings.ToLower(i.Label()), search) && (state != "obsolete" || i.Ended())
		}) {
			row := s.itemRow(tx, i, now)
			if (state == "released" && (row.Current.ID == 0 || i.ObsoleteAt(now))) || (state == "new" && row.Current.ID != 0) || (state == "work" && row.Open.ID == 0) {
				continue
			}
			out = append(out, row)
		}
		return nil
	})
	sort.SliceStable(out, func(i, j int) bool { return out[i].Item.Number < out[j].Item.Number })
	return out, err
}

// RevisionRow is a released revision with its change order.
type RevisionRow struct {
	Revision
	Change Change
	State  string // in force, later, replaced
}

// ItemView is everything about one item at a day.
type ItemView struct {
	ItemRow
	At        time.Time
	Shown     Revision // revision in force at At
	Revisions []RevisionRow
	Parts     []BOMRow
	PartsCost float64
	Used      []BOMRow
	Places    []Place
	Requests  []Request
	Baseline  bool // the parts list may be entered without a change order
	History   []audit.Entry
}

// Item returns one item. The parts list and the revision are those valid at
// the given day, zero meaning now.
func (s *Service) Item(id int64, at time.Time) (v ItemView, err error) {
	err = s.db.View(func(tx *store.Tx) error {
		i, err := s.items.Get(tx, id)
		if err != nil {
			return err
		}
		now := s.now()
		if at.IsZero() {
			at = now
		}
		v.ItemRow, v.At = s.itemRow(tx, i, now), at
		revs := s.revs(tx, id)
		v.Shown, _ = current(revs, at)
		for n := len(revs) - 1; n >= 0; n-- {
			r := RevisionRow{Revision: revs[n], State: "replaced"}
			switch {
			case r.EffectiveFrom.After(now):
				r.State = "later"
			case r.ID == v.Current.ID && !i.ObsoleteAt(now):
				r.State = "in force"
			}
			if r.ChangeID != 0 {
				if r.Change, err = s.changes.Get(tx, r.ChangeID); err != nil {
					return err
				}
			}
			v.Revisions = append(v.Revisions, r)
		}
		if v.Parts, err = s.partsList(tx, id, at); err != nil {
			return err
		}
		for _, p := range v.Parts {
			v.PartsCost += p.Cost()
		}
		if v.Used, err = s.whereUsed(tx, id, now); err != nil {
			return err
		}
		v.Places = s.places.List(tx, func(p Place) bool { return p.ItemID == id })
		v.Requests = s.requests.List(tx, func(r Request) bool { return r.ItemID == id })
		slices.Reverse(v.Requests)
		_, notBaseline := s.baseline(tx, id)
		v.Baseline = notBaseline == nil
		v.History = s.log.For(tx, "item", id)
		return nil
	})
	return v, err
}

// ItemByNumber finds an item for the API.
func (s *Service) ItemByNumber(number string) (ItemView, error) {
	var id int64
	err := s.db.View(func(tx *store.Tx) error {
		i, ok := s.items.First(tx, func(i Item) bool { return same(i.Number, number) })
		if !ok {
			return store.ErrNotFound
		}
		id = i.ID
		return nil
	})
	if err != nil {
		return ItemView{}, err
	}
	return s.Item(id, time.Time{})
}

// RevisionFile returns a released drawing. The name of a drawing that is not
// in force says so, because files outlive the page they came from.
func (s *Service) RevisionFile(id int64) (name string, data []byte, err error) {
	err = s.db.View(func(tx *store.Tx) error {
		r, err := s.revisions.Get(tx, id)
		if err != nil {
			return err
		}
		if r.BlobID == 0 {
			return store.ErrNotFound
		}
		i, err := s.items.Get(tx, r.ItemID)
		if err != nil {
			return err
		}
		now := s.now()
		cur, _ := current(s.revs(tx, i.ID), now)
		prefix := "REPLACED-"
		switch {
		case r.EffectiveFrom.After(now):
			prefix = "VALID-FROM-" + r.EffectiveFrom.Local().Format("2006-01-02") + "-"
		case i.ObsoleteAt(now):
			prefix = "OBSOLETE-"
		case r.ID == cur.ID:
			prefix = ""
		}
		b, err := s.blobs.Get(tx, r.BlobID)
		name, data = prefix+i.Number+"-rev-"+r.Label+"-"+r.FileName, b.Data
		return err
	})
	return name, data, err
}

// LineFile returns the drawing of a change that is not released.
func (s *Service) LineFile(id int64) (name string, data []byte, err error) {
	err = s.db.View(func(tx *store.Tx) error {
		l, err := s.lines.Get(tx, id)
		if err != nil {
			return err
		}
		if l.BlobID == 0 {
			return store.ErrNotFound
		}
		i, err := s.items.Get(tx, l.ItemID)
		if err != nil {
			return err
		}
		c, err := s.changes.Get(tx, l.ChangeID)
		if err != nil {
			return err
		}
		prefix := "NOT-RELEASED-"
		if !c.Open() && c.Status != Cancelled {
			prefix = ""
		}
		b, err := s.blobs.Get(tx, l.BlobID)
		name, data = prefix+c.Number+"-"+i.Number+"-rev-"+l.NewRev+"-"+l.FileName, b.Data
		return err
	})
	return name, data, err
}

// RequestRow is a request with its item and change order.
type RequestRow struct {
	Request
	Item   Item
	Change Change
}

func (s *Service) requestRow(tx *store.Tx, r Request) (RequestRow, error) {
	row := RequestRow{Request: r}
	var err error
	if row.Item, err = s.items.Get(tx, r.ItemID); err == nil && r.ChangeID != 0 {
		row.Change, err = s.changes.Get(tx, r.ChangeID)
	}
	return row, err
}

// Requests lists requests, newest first.
func (s *Service) Requests(status, search string) (out []RequestRow, err error) {
	search = strings.ToLower(strings.TrimSpace(search))
	err = s.db.View(func(tx *store.Tx) error {
		for _, r := range s.requests.List(tx, func(r Request) bool { return status == "" || r.Status == status }) {
			row, err := s.requestRow(tx, r)
			if err != nil {
				return err
			}
			if strings.Contains(strings.ToLower(row.Item.Label()+" "+r.Problem+" "+r.By), search) {
				out = append(out, row)
			}
		}
		return nil
	})
	slices.Reverse(out)
	return out, err
}

// Request returns one request and the changes it could be added to.
func (s *Service) Request(id int64) (row RequestRow, open []Change, err error) {
	err = s.db.View(func(tx *store.Tx) error {
		r, err := s.requests.Get(tx, id)
		if err != nil {
			return err
		}
		open = s.changes.List(tx, Change.Open)
		row, err = s.requestRow(tx, r)
		return err
	})
	return row, open, err
}

// ChangeRow is a change order in a list.
type ChangeRow struct {
	Change  Change
	Items   []string
	Waiting []string // departments that have not decided
	Tasks   int
	Done    int
	Late    bool
}

func (s *Service) changeRow(tx *store.Tx, c Change) (ChangeRow, error) {
	row := ChangeRow{Change: c}
	for _, l := range s.lines.List(tx, func(l Line) bool { return l.ChangeID == c.ID }) {
		i, err := s.items.Get(tx, l.ItemID)
		if err != nil {
			return row, err
		}
		row.Items = append(row.Items, i.Number)
	}
	if c.Status == InReview {
		for _, r := range s.round(tx, c) {
			if r.Decision == "" {
				d, err := s.departments.Get(tx, r.DepartmentID)
				if err != nil {
					return row, err
				}
				row.Waiting = append(row.Waiting, d.Name)
			}
		}
		row.Late = s.now().Sub(c.SubmitAt) > time.Duration(s.rules(tx).ReviewDays)*24*time.Hour
	}
	for _, t := range s.tasks.List(tx, func(t Task) bool { return t.ChangeID == c.ID }) {
		row.Tasks++
		if t.Done() {
			row.Done++
		}
	}
	return row, nil
}

// ChangeFilter selects change orders.
type ChangeFilter struct {
	Search string
	Status string // a state, or "open" for everything before release
	Reason string
	Since  time.Time // released at or after
}

// Changes lists change orders, newest first.
func (s *Service) Changes(f ChangeFilter) (out []ChangeRow, err error) {
	search := strings.ToLower(strings.TrimSpace(f.Search))
	err = s.db.View(func(tx *store.Tx) error {
		for _, c := range s.changes.List(tx, func(c Change) bool {
			return (f.Status == "" || c.Status == f.Status || (f.Status == "open" && c.Open())) && (f.Reason == "" || c.Reason == f.Reason) &&
				(f.Since.IsZero() || (!c.ReleasedAt.IsZero() && !c.ReleasedAt.Before(f.Since)))
		}) {
			row, err := s.changeRow(tx, c)
			if err != nil {
				return err
			}
			if strings.Contains(strings.ToLower(c.Number+" "+c.Title+" "+c.CreatedBy+" "+strings.Join(row.Items, " ")), search) {
				out = append(out, row)
			}
		}
		return nil
	})
	slices.Reverse(out)
	return out, err
}

// LineView is an affected item of a change.
type LineView struct {
	Line
	Item   Item
	OldRev Revision // released revision that this line replaces
	Used   []BOMRow
	Cost   float64
	Prints int
}

// EditView is a planned change of a parts list.
type EditView struct {
	BOMEdit
	Parent, Child Item
	OldQty        float64
}

// ReviewView is a review with its department.
type ReviewView struct {
	Review
	Department Department
	Members    []string
	Mine       bool // the viewer can decide it
}

// TaskRow is a task with its change order.
type TaskRow struct {
	Task
	Change     Change
	Department string
	Late       bool
}

// ChangeView is everything about one change order.
type ChangeView struct {
	Change   Change
	Lines    []LineView
	Edits    []EditView
	Reviews  []ReviewView // present round
	Earlier  []ReviewView // rounds before, decisions only
	Extra    []string     // departments asked in addition
	Tasks    []TaskRow
	OpenTask int
	Requests []RequestRow
	Problems []Problem
	Cost     float64 // one-off cost + old pieces
	Annual   float64 // saving per piece × pieces per year
	Payback  float64 // months, zero when it never pays back
	Author   bool
	History  []audit.Entry
}

func (s *Service) taskRow(tx *store.Tx, t Task, c Change) (TaskRow, error) {
	row := TaskRow{Task: t, Change: c, Department: "Anybody"}
	if t.DepartmentID != 0 {
		d, err := s.departments.Get(tx, t.DepartmentID)
		if err != nil {
			return row, err
		}
		row.Department = d.Name
	}
	if row.Due.IsZero() {
		row.Due = c.Effective
	}
	row.Late = !t.Done() && c.Status == Released && !row.Due.IsZero() && Day(s.now()).After(row.Due)
	return row, nil
}

// Change returns one change order as seen by a person.
func (s *Service) Change(id int64, viewer string) (v ChangeView, err error) {
	err = s.db.View(func(tx *store.Tx) error {
		c, err := s.changes.Get(tx, id)
		if err != nil {
			return err
		}
		now := s.now()
		v.Change, v.Author = c, c.Wrote(viewer)
		for _, l := range s.lines.List(tx, func(l Line) bool { return l.ChangeID == id }) {
			x := LineView{Line: l, Prints: s.places.Count(tx, func(p Place) bool { return p.ItemID == l.ItemID })}
			if x.Item, err = s.items.Get(tx, l.ItemID); err != nil {
				return err
			}
			if c.ReleasedAt.IsZero() {
				x.UnitCost = x.Item.UnitCost
			}
			x.Cost = l.Cost(x.UnitCost)
			for _, r := range s.revs(tx, l.ItemID) {
				if r.Label == l.FromRev {
					x.OldRev = r
				}
			}
			if x.Used, err = s.whereUsed(tx, l.ItemID, now); err != nil {
				return err
			}
			v.Lines = append(v.Lines, x)
		}
		if err := s.changeEdits(tx, &v); err != nil {
			return err
		}
		if err := s.changeReviews(tx, &v, viewer); err != nil {
			return err
		}
		for _, t := range s.tasks.List(tx, func(t Task) bool { return t.ChangeID == id }) {
			row, err := s.taskRow(tx, t, c)
			if err != nil {
				return err
			}
			if !t.Done() {
				v.OpenTask++
			}
			v.Tasks = append(v.Tasks, row)
		}
		for _, r := range s.requests.List(tx, func(r Request) bool { return r.ChangeID == id }) {
			row, err := s.requestRow(tx, r)
			if err != nil {
				return err
			}
			v.Requests = append(v.Requests, row)
		}
		if c.Open() {
			if v.Problems, err = s.problems(tx, c); err != nil {
				return err
			}
		}
		if v.Cost = c.Cost; c.ReleasedAt.IsZero() {
			if v.Cost, err = s.cost(tx, c); err != nil {
				return err
			}
		}
		v.Annual, v.Payback = payback(v.Cost, c.Saving, c.AnnualQty)
		v.History = s.log.For(tx, "change", id)
		return nil
	})
	return v, err
}

// payback returns the saving per year and the months until the cost is
// earned back: cost ÷ (saving per year ÷ 12).
func payback(cost, saving float64, qty int64) (annual, months float64) {
	annual = saving * float64(qty)
	if annual > 0 && cost > 0 {
		months = cost / (annual / 12)
	}
	return annual, months
}

func (s *Service) changeEdits(tx *store.Tx, v *ChangeView) error {
	for _, e := range s.edits.List(tx, func(e BOMEdit) bool { return e.ChangeID == v.Change.ID }) {
		x := EditView{BOMEdit: e}
		var err error
		if x.Parent, err = s.items.Get(tx, e.ParentID); err != nil {
			return err
		}
		if x.Child, err = s.items.Get(tx, e.ChildID); err != nil {
			return err
		}
		// Before release the old line is the live one, afterwards the one
		// that this change ended.
		for _, l := range s.bom.List(tx, func(l BOMLine) bool { return l.ParentID == e.ParentID && l.ChildID == e.ChildID }) {
			if (v.Change.Open() && l.To.IsZero()) || l.RemovedBy == e.ChangeID {
				x.OldQty = l.Qty
			}
		}
		v.Edits = append(v.Edits, x)
	}
	return nil
}

func (s *Service) changeReviews(tx *store.Tx, v *ChangeView, viewer string) error {
	c := v.Change
	for _, r := range s.reviews.List(tx, func(r Review) bool { return r.ChangeID == c.ID }) {
		d, err := s.departments.Get(tx, r.DepartmentID)
		if err != nil {
			return err
		}
		x := ReviewView{Review: r, Department: d, Members: s.memberNames(tx, d.ID)}
		if r.Round == c.Round && (c.Status != Draft && c.Status != Cancelled) {
			x.Mine = c.Status == InReview && r.Decision == "" && !v.Author && slices.Contains(x.Members, viewer)
			v.Reviews = append(v.Reviews, x)
		} else if r.Decision != "" {
			v.Earlier = append(v.Earlier, x)
		}
	}
	for _, d := range s.departments.List(tx, func(d Department) bool { return slices.Contains(c.Departments, d.ID) }) {
		v.Extra = append(v.Extra, d.Name)
	}
	return nil
}

// Line returns one affected item for editing.
func (s *Service) Line(id int64) (v LineView, c Change, err error) {
	err = s.db.View(func(tx *store.Tx) error {
		if v.Line, err = s.lines.Get(tx, id); err != nil {
			return err
		}
		if v.Item, err = s.items.Get(tx, v.ItemID); err != nil {
			return err
		}
		if c, err = s.changes.Get(tx, v.ChangeID); err == nil && c.Status != Draft {
			err = fault.Invalid("", "%s is not a draft, so its content cannot be changed.", c.Number)
		}
		return err
	})
	return v, c, err
}

// Tasks lists tasks of released changes by due date. state is open, late or
// done.
func (s *Service) Tasks(state string, departmentID int64) (out []TaskRow, err error) {
	err = s.db.View(func(tx *store.Tx) error {
		var err error
		out, err = s.taskRows(tx, state, departmentID)
		return err
	})
	return out, err
}

func (s *Service) taskRows(tx *store.Tx, state string, departmentID int64) ([]TaskRow, error) {
	var out []TaskRow
	for _, t := range s.tasks.List(tx, func(t Task) bool {
		return t.Done() == (state == "done") && (departmentID == 0 || t.DepartmentID == departmentID)
	}) {
		c, err := s.changes.Get(tx, t.ChangeID)
		if err != nil {
			return nil, err
		}
		if c.Status != Released && c.Status != Closed {
			continue
		}
		row, err := s.taskRow(tx, t, c)
		if err != nil {
			return nil, err
		}
		if state != "late" || row.Late {
			out = append(out, row)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Due.Before(out[j].Due) })
	return out, nil
}

// Overview is the start page.
type Overview struct {
	Mine      []ChangeRow // waiting for a decision of the viewer
	InReview  []ChangeRow
	Approved  []ChangeRow
	Coming    []ChangeRow // released, not in force yet
	Ready     []ChangeRow // in force, all tasks done, not closed
	Drafts    int
	Requests  int
	OpenTasks int
	Late      []TaskRow
}

// Overview collects what needs attention.
func (s *Service) Overview(viewer string) (v Overview, err error) {
	err = s.db.View(func(tx *store.Tx) error {
		now := s.now()
		for _, c := range s.changes.List(tx, func(c Change) bool { return c.Status != Closed && c.Status != Cancelled }) {
			row, err := s.changeRow(tx, c)
			if err != nil {
				return err
			}
			switch {
			case c.Status == Draft:
				v.Drafts++
			case c.Status == InReview:
				v.InReview = append(v.InReview, row)
				if c.Wrote(viewer) {
					break
				}
				for _, r := range s.round(tx, c) {
					if r.Decision == "" && slices.Contains(s.memberNames(tx, r.DepartmentID), viewer) {
						v.Mine = append(v.Mine, row)
						break
					}
				}
			case c.Status == Approved:
				v.Approved = append(v.Approved, row)
			case c.Effective.After(now):
				v.Coming = append(v.Coming, row)
			case row.Tasks == row.Done:
				v.Ready = append(v.Ready, row)
			}
		}
		v.Requests = s.requests.Count(tx, func(r Request) bool { return r.Status == RequestOpen })
		open, err := s.taskRows(tx, "open", 0)
		if err != nil {
			return err
		}
		v.OpenTasks = len(open)
		for _, t := range open {
			if t.Late {
				v.Late = append(v.Late, t)
			}
		}
		return nil
	})
	return v, err
}

// Count is a label with a number.
type Count struct {
	Label string
	N     float64
}

// Report counts the changes released in a period.
type Report struct {
	Released  int
	FirstPass int
	Urgent    int
	Cost      float64
	Annual    float64
	Lead      time.Duration // mean, first submission to release
	Cancelled int
	Rejected  int // rejections given in the period
	ByReason  []Count
	Decide    []Count // mean days to a decision per department
	Items     []Count // items with most revisions
}

// FirstPassRate = changes approved in the first round ÷ released changes.
func (r Report) FirstPassRate() float64 {
	if r.Released == 0 {
		return 0
	}
	return float64(r.FirstPass) / float64(r.Released) * 100
}

func ranked(m map[string]float64, limit int) []Count {
	out := make([]Count, 0, len(m))
	for k, n := range m {
		out = append(out, Count{k, n})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].N != out[j].N {
			return out[i].N > out[j].N
		}
		return out[i].Label < out[j].Label
	})
	return out[:min(limit, len(out))]
}

// Report evaluates the period from inclusive to exclusive.
func (s *Service) Report(from, to time.Time) (r Report, err error) {
	in := func(t time.Time) bool { return !t.IsZero() && !t.Before(from) && t.Before(to) }
	reasons, items := map[string]float64{}, map[string]float64{}
	days, decided := map[string]float64{}, map[string]float64{}
	err = s.db.View(func(tx *store.Tx) error {
		var lead time.Duration
		for _, c := range s.changes.List(tx, nil) {
			if c.Status == Cancelled && in(c.EndedAt) {
				r.Cancelled++
			}
			if !in(c.ReleasedAt) {
				continue
			}
			r.Released++
			if c.Round == 1 {
				r.FirstPass++
			}
			if c.Urgent {
				r.Urgent++
			}
			r.Cost += c.Cost
			r.Annual += c.Saving * float64(c.AnnualQty)
			lead += c.ReleasedAt.Sub(c.FirstAt)
			reasons[c.ReasonText()]++
		}
		if r.Released > 0 {
			r.Lead = lead / time.Duration(r.Released)
		}
		for _, x := range s.reviews.List(tx, func(x Review) bool { return x.Decision != "" && in(x.DecidedAt) }) {
			d, err := s.departments.Get(tx, x.DepartmentID)
			if err != nil {
				return err
			}
			days[d.Name] += x.DecidedAt.Sub(x.CreatedAt).Hours() / 24
			decided[d.Name]++
			if x.Decision == No {
				r.Rejected++
			}
		}
		for _, x := range s.revisions.List(tx, func(x Revision) bool { return x.ChangeID != 0 && in(x.CreatedAt) }) {
			i, err := s.items.Get(tx, x.ItemID)
			if err != nil {
				return err
			}
			items[i.Number]++
		}
		return nil
	})
	for name, n := range decided {
		days[name] /= n
	}
	r.ByReason, r.Decide, r.Items = ranked(reasons, 10), ranked(days, 20), ranked(items, 10)
	return r, err
}
