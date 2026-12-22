// Package domain holds parts, revisions, parts lists and change orders, and
// the rules for releasing a change.
package domain

import (
	"slices"
	"strings"
	"time"

	"zenvosoft.com/engineering-change-order-system/internal/platform/store"
)

// Settings are the change rules. One record exists after the first save.
type Settings struct {
	store.Meta
	FirstRev   string `json:"first_rev"`   // revision of a part released for the first time
	NewNumber  bool   `json:"new_number"`  // a part that is not interchangeable needs a new number
	NeedFile   bool   `json:"need_file"`   // a new revision needs a drawing file
	ReviewDays int64  `json:"review_days"` // a review older than this is late
}

func defaults() Settings {
	return Settings{FirstRev: "A", NewNumber: true, NeedFile: true, ReviewDays: 5}
}

// Department takes part in reviews. Required ones review every change.
type Department struct {
	store.Meta
	Name     string `json:"name"`
	Required bool   `json:"required"`
	Active   bool   `json:"active"`
}

// Member may decide reviews for a department.
type Member struct {
	store.Meta
	DepartmentID int64  `json:"department_id"`
	Username     string `json:"username"`
}

// Item kinds.
const (
	Part     = "part"
	Assembly = "assembly"
	Document = "document"
)

// Item is a part, assembly or document under change control.
type Item struct {
	store.Meta
	Number       string    `json:"number"`
	Title        string    `json:"title"`
	Kind         string    `json:"kind"`
	Bought       bool      `json:"bought"`
	Unit         string    `json:"unit"`
	UnitCost     float64   `json:"unit_cost"`
	ObsoleteFrom time.Time `json:"obsolete_from"` // zero while the item is alive
	ObsoleteBy   int64     `json:"obsolete_by"`   // change that ended the item
}

// Label is the number with the title.
func (i Item) Label() string { return strings.TrimSpace(i.Number + " " + i.Title) }

// Ended reports whether the item is obsolete now or has an end date.
func (i Item) Ended() bool { return !i.ObsoleteFrom.IsZero() }

// ObsoleteAt reports whether the item is obsolete at t.
func (i Item) ObsoleteAt(t time.Time) bool { return i.Ended() && !t.Before(i.ObsoleteFrom) }

// KindText names the kind.
func (i Item) KindText() string {
	switch i.Kind {
	case Assembly:
		return "Assembly"
	case Document:
		return "Document"
	}
	if i.Bought {
		return "Bought part"
	}
	return "Made part"
}

// Revision is a released revision. Revisions that are still in work live in
// the lines of their change order.
type Revision struct {
	store.Meta
	ItemID        int64     `json:"item_id"`
	Label         string    `json:"label"`
	ChangeID      int64     `json:"change_id"` // zero for the state taken over at the start
	EffectiveFrom time.Time `json:"effective_from"`
	Note          string    `json:"note"`
	By            string    `json:"by"`
	File
}

// File describes a stored drawing.
type File struct {
	FileName string `json:"file_name"`
	BlobID   int64  `json:"blob_id"`
	SHA      string `json:"sha256"`
	Size     int64  `json:"size"`
}

// ShortSHA is enough to compare two prints by eye.
func (f File) ShortSHA() string { return f.SHA[:min(12, len(f.SHA))] }

// Blob holds the bytes of one file. Equal files share a blob.
type Blob struct {
	store.Meta
	SHA  string `json:"sha256"`
	Data []byte `json:"data"`
}

// BOMLine says that a parent needs Qty of a child between From and To.
type BOMLine struct {
	store.Meta
	ParentID  int64     `json:"parent_id"`
	ChildID   int64     `json:"child_id"`
	Qty       float64   `json:"qty"`
	Position  string    `json:"position"`
	From      time.Time `json:"from"`
	To        time.Time `json:"to"` // zero while no end is planned
	AddedBy   int64     `json:"added_by"`
	RemovedBy int64     `json:"removed_by"`
}

// ValidAt reports whether the line belongs to the parts list at t.
func (l BOMLine) ValidAt(t time.Time) bool {
	return !t.Before(l.From) && (l.To.IsZero() || t.Before(l.To))
}

// Place holds a controlled print that must be exchanged after a change.
type Place struct {
	store.Meta
	ItemID int64  `json:"item_id"`
	Name   string `json:"name"`
}

// Request states.
const (
	RequestOpen     = "open"
	RequestAccepted = "accepted"
	RequestDeclined = "declined"
)

// Request is a problem or idea that may lead to a change order.
type Request struct {
	store.Meta
	ItemID     int64     `json:"item_id"`
	Problem    string    `json:"problem"`
	Proposal   string    `json:"proposal"`
	By         string    `json:"by"`
	Status     string    `json:"status"`
	ChangeID   int64     `json:"change_id"`
	Answer     string    `json:"answer"`
	AnsweredBy string    `json:"answered_by"`
	AnsweredAt time.Time `json:"answered_at"`
}

// Change states. A rejected or recalled change goes back to draft.
const (
	Draft     = "draft"
	InReview  = "review"
	Approved  = "approved"
	Released  = "released"
	Closed    = "closed"
	Cancelled = "cancelled"
)

// Reasons for a change.
const (
	ReasonDefect   = "defect"
	ReasonDrawing  = "drawing"
	ReasonCustomer = "customer"
	ReasonCost     = "cost"
	ReasonSupplier = "supplier"
	ReasonProcess  = "process"
	ReasonNew      = "new"
)

// Reasons lists the reasons with their names, in the order of the form.
var Reasons = [][2]string{
	{ReasonDefect, "Defect or complaint"}, {ReasonDrawing, "Error in the drawing"}, {ReasonCustomer, "Customer request"},
	{ReasonCost, "Cost reduction"}, {ReasonSupplier, "Supplier or material"}, {ReasonProcess, "Easier to make"}, {ReasonNew, "New product"},
}

// Change is an engineering change order.
type Change struct {
	store.Meta
	Number      string  `json:"number"`
	Title       string  `json:"title"`
	Reason      string  `json:"reason"`
	Urgent      bool    `json:"urgent"`
	Description string  `json:"description"`
	OneOffCost  float64 `json:"one_off_cost"` // tools, programs, tests
	Saving      float64 `json:"saving"`       // per piece, may be negative
	AnnualQty   int64   `json:"annual_qty"`
	Departments []int64 `json:"departments"` // asked in addition to the required ones

	Status     string    `json:"status"`
	Round      int64     `json:"round"` // counts submissions
	CreatedBy  string    `json:"created_by"`
	Editors    []string  `json:"editors"` // others who changed the draft
	FirstAt    time.Time `json:"first_submitted_at"`
	SubmitAt   time.Time `json:"submitted_at"`
	SubmitBy   string    `json:"submitted_by"`
	ApprovedAt time.Time `json:"approved_at"`
	ReleasedAt time.Time `json:"released_at"`
	ReleasedBy string    `json:"released_by"`
	Effective  time.Time `json:"effective_from"`
	EffectNote string    `json:"effect_note"` // first serial number, lot or order
	EndedAt    time.Time `json:"ended_at"`    // closed or cancelled
	EndedBy    string    `json:"ended_by"`
	EndNote    string    `json:"end_note"`
	Cost       float64   `json:"cost"` // fixed at release
}

// Wrote reports whether a person had a hand in the change and so cannot
// approve it.
func (c Change) Wrote(name string) bool {
	return name == c.CreatedBy || name == c.SubmitBy || slices.Contains(c.Editors, name)
}

// Open reports whether the change still blocks its items for other changes.
func (c Change) Open() bool {
	return c.Status == Draft || c.Status == InReview || c.Status == Approved
}

// StatusText names the state.
func (c Change) StatusText() string {
	switch c.Status {
	case InReview:
		return "In review"
	case Approved:
		return "Approved, not released"
	case Released:
		return "Released"
	case Closed:
		return "Closed"
	case Cancelled:
		return "Cancelled"
	}
	if c.Round > 0 {
		return "Draft, sent back"
	}
	return "Draft"
}

// ReasonText names the reason.
func (c Change) ReasonText() string { return reasonText(c.Reason) }

func reasonText(key string) string {
	for _, r := range Reasons {
		if r[0] == key {
			return r[1]
		}
	}
	return key
}

// Actions on an item.
const (
	Revise   = "revise"   // next revision of a released item
	Release  = "release"  // first revision of a new item
	Obsolete = "obsolete" // no longer used
)

// What happens to pieces made to the old state.
const (
	UseUp  = "use"
	Rework = "rework"
	Scrap  = "scrap"
	Return = "return"
)

// Line is one affected item of a change.
type Line struct {
	store.Meta
	ChangeID   int64   `json:"change_id"`
	ItemID     int64   `json:"item_id"`
	Action     string  `json:"action"`
	FromRev    string  `json:"from_rev"`
	NewRev     string  `json:"new_rev"`
	Fits       bool    `json:"interchangeable"` // old and new pieces can replace each other
	What       string  `json:"what"`            // from what to what
	StockQty   float64 `json:"stock_qty"`       // in stock and in process
	Stock      string  `json:"stock"`
	ReworkCost float64 `json:"rework_cost"` // per piece
	UnitCost   float64 `json:"unit_cost"`   // of the item, fixed at release
	File
}

// ActionText names the action with the revisions.
func (l Line) ActionText() string {
	switch l.Action {
	case Release:
		return "First release, revision " + l.NewRev
	case Obsolete:
		return "Obsolete, last revision " + l.FromRev
	}
	return "Revision " + l.FromRev + " to " + l.NewRev
}

// StockText names what happens to old pieces.
func (l Line) StockText() string {
	switch l.Stock {
	case UseUp:
		return "Use up"
	case Rework:
		return "Rework"
	case Scrap:
		return "Scrap"
	case Return:
		return "Return to supplier"
	}
	return "Not decided"
}

// Cost of the old pieces: scrap = pieces × unit cost, rework = pieces ×
// rework cost. Pieces that are used up or returned count as zero.
func (l Line) Cost(unitCost float64) float64 {
	switch l.Stock {
	case Scrap:
		return l.StockQty * unitCost
	case Rework:
		return l.StockQty * l.ReworkCost
	}
	return 0
}

// Kinds of parts list edits.
const (
	BOMAdd    = "add"
	BOMRemove = "remove"
	BOMQty    = "qty"
)

// BOMEdit changes one line of a parts list when the change takes effect.
type BOMEdit struct {
	store.Meta
	ChangeID int64   `json:"change_id"`
	ParentID int64   `json:"parent_id"`
	Kind     string  `json:"kind"`
	ChildID  int64   `json:"child_id"`
	Qty      float64 `json:"qty"`
	Position string  `json:"position"`
}

// Review decisions. Empty means waiting.
const (
	Yes = "approved"
	No  = "rejected"
)

// Review is the decision of one department in one round.
type Review struct {
	store.Meta
	ChangeID     int64     `json:"change_id"`
	Round        int64     `json:"round"`
	DepartmentID int64     `json:"department_id"`
	Decision     string    `json:"decision"`
	By           string    `json:"by"`
	Note         string    `json:"note"`
	DecidedAt    time.Time `json:"decided_at"`
	Ended        bool      `json:"ended"` // the round ended before a decision
}

// Task is work that a change causes outside the drawing office.
type Task struct {
	store.Meta
	ChangeID     int64     `json:"change_id"`
	DepartmentID int64     `json:"department_id"` // zero = anybody
	Text         string    `json:"text"`
	Due          time.Time `json:"due"` // zero = when the change takes effect
	DoneBy       string    `json:"done_by"`
	DoneAt       time.Time `json:"done_at"`
	Note         string    `json:"note"`
}

// Done reports whether the task is finished.
func (t Task) Done() bool { return t.DoneBy != "" }

// Day is the start of the local day of t.
func Day(t time.Time) time.Time {
	t = t.Local()
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.Local)
}

// revLetters are the letters used for revisions. ASME Y14.35 leaves out I, O,
// Q, S, X and Z because they are easily misread.
const revLetters = "ABCDEFGHJKLMNPRTUVWY"

// NextRev proposes the revision after rev: numbers count up and keep their
// leading zeros, letters follow revLetters, Y is followed by AA. It returns an
// empty string when it does not know the scheme.
func NextRev(rev string) string {
	if rev == "" {
		return ""
	}
	digits := []byte(rev)
	for i := len(digits) - 1; i >= 0; i-- {
		if digits[i] < '0' || digits[i] > '9' {
			break
		}
		if digits[i] != '9' {
			digits[i]++
			return string(digits)
		}
		digits[i] = '0'
		if i == 0 {
			return "1" + string(digits)
		}
	}
	letters := []byte(strings.ToUpper(rev))
	for i := len(letters) - 1; i >= 0; i-- {
		n := strings.IndexByte(revLetters, letters[i])
		if n < 0 {
			return ""
		}
		if n < len(revLetters)-1 {
			letters[i] = revLetters[n+1]
			return string(letters)
		}
		letters[i] = 'A'
	}
	return "A" + string(letters)
}

func same(a, b string) bool { return strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(b)) }
