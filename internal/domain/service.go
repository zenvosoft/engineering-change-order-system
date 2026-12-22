package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"sort"
	"strings"
	"time"

	"zenvosoft.com/engineering-change-order-system/internal/platform/audit"
	"zenvosoft.com/engineering-change-order-system/internal/platform/fault"
	"zenvosoft.com/engineering-change-order-system/internal/platform/store"
)

// Service is the entry point to all operations.
type Service struct {
	db          *store.DB
	log         *audit.Log
	now         func() time.Time
	settings    *store.Table[Settings, *Settings]
	departments *store.Table[Department, *Department]
	members     *store.Table[Member, *Member]
	items       *store.Table[Item, *Item]
	revisions   *store.Table[Revision, *Revision]
	blobs       *store.Table[Blob, *Blob]
	bom         *store.Table[BOMLine, *BOMLine]
	places      *store.Table[Place, *Place]
	requests    *store.Table[Request, *Request]
	changes     *store.Table[Change, *Change]
	lines       *store.Table[Line, *Line]
	edits       *store.Table[BOMEdit, *BOMEdit]
	reviews     *store.Table[Review, *Review]
	tasks       *store.Table[Task, *Task]
}

// New registers the tables.
func New(db *store.DB, log *audit.Log) *Service {
	return &Service{
		db: db, log: log, now: time.Now,
		settings:    store.NewTable[Settings](db, "settings"),
		departments: store.NewTable[Department](db, "departments"),
		members:     store.NewTable[Member](db, "members"),
		items:       store.NewTable[Item](db, "items"),
		revisions:   store.NewTable[Revision](db, "revisions"),
		blobs:       store.NewTable[Blob](db, "blobs"),
		bom:         store.NewTable[BOMLine](db, "bom"),
		places:      store.NewTable[Place](db, "places"),
		requests:    store.NewTable[Request](db, "requests"),
		changes:     store.NewTable[Change](db, "changes"),
		lines:       store.NewTable[Line](db, "lines"),
		edits:       store.NewTable[BOMEdit](db, "bom_edits"),
		reviews:     store.NewTable[Review](db, "reviews"),
		tasks:       store.NewTable[Task](db, "tasks"),
	}
}

func (s *Service) rules(tx *store.Tx) Settings {
	if v, ok := s.settings.First(tx, nil); ok {
		return v
	}
	return defaults()
}

// Settings returns the change rules.
func (s *Service) Settings() (v Settings, err error) {
	err = s.db.View(func(tx *store.Tx) error {
		v = s.rules(tx)
		return nil
	})
	return v, err
}

// SaveSettings replaces the change rules.
func (s *Service) SaveSettings(actor string, v Settings) error {
	return s.db.Update(func(tx *store.Tx) error {
		old, exists := s.settings.First(tx, nil)
		var err error
		if exists {
			v.Meta = old.Meta
			err = s.settings.Update(tx, &v)
		} else {
			err = s.settings.Insert(tx, &v)
		}
		if err != nil {
			return err
		}
		word := map[bool]string{true: "yes", false: "no"}
		return s.log.Add(tx, actor, "changed", "settings", v.ID,
			"New number when not interchangeable: "+word[v.NewNumber]+", drawing file required: "+word[v.NeedFile])
	})
}

// DepartmentRow is a department with its members.
type DepartmentRow struct {
	Department
	Members []string
}

// Departments lists all departments by name.
func (s *Service) Departments(activeOnly bool) (out []DepartmentRow, err error) {
	err = s.db.View(func(tx *store.Tx) error {
		for _, d := range s.departments.List(tx, func(d Department) bool { return d.Active || !activeOnly }) {
			out = append(out, DepartmentRow{d, s.memberNames(tx, d.ID)})
		}
		return nil
	})
	sort.SliceStable(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, err
}

func (s *Service) memberNames(tx *store.Tx, id int64) []string {
	var names []string
	for _, m := range s.members.List(tx, func(m Member) bool { return m.DepartmentID == id }) {
		names = append(names, m.Username)
	}
	sort.Strings(names)
	return names
}

// Department returns one department.
func (s *Service) Department(id int64) (out DepartmentRow, err error) {
	err = s.db.View(func(tx *store.Tx) error {
		d, err := s.departments.Get(tx, id)
		out = DepartmentRow{d, s.memberNames(tx, id)}
		return err
	})
	return out, err
}

// SaveDepartment adds a department when d.ID is zero and changes it otherwise.
// members replaces the list of people who may decide for it.
func (s *Service) SaveDepartment(actor string, d Department, members []string) (int64, error) {
	err := s.db.Update(func(tx *store.Tx) error {
		if _, taken := s.departments.First(tx, func(x Department) bool { return x.ID != d.ID && same(x.Name, d.Name) }); taken {
			return fault.Invalid("name", "Department %s already exists.", d.Name)
		}
		action := "changed"
		if d.ID == 0 {
			action, d.Active = "created", true
			if err := s.departments.Insert(tx, &d); err != nil {
				return err
			}
		} else {
			old, err := s.departments.Get(tx, d.ID)
			if err != nil {
				return err
			}
			if old.Active && !d.Active && s.reviews.Count(tx, func(r Review) bool { return r.DepartmentID == d.ID && r.Decision == "" && !r.Ended }) > 0 {
				return fault.Invalid("active", "%s still has open reviews. Decide them first.", d.Name)
			}
			d.Meta = old.Meta
			if err := s.departments.Update(tx, &d); err != nil {
				return err
			}
		}
		for _, m := range s.members.List(tx, func(m Member) bool { return m.DepartmentID == d.ID && !slices.Contains(members, m.Username) }) {
			if err := s.members.Delete(tx, m.ID); err != nil {
				return err
			}
		}
		have := s.memberNames(tx, d.ID)
		for _, name := range members {
			if !slices.Contains(have, name) {
				if err := s.members.Insert(tx, &Member{DepartmentID: d.ID, Username: name}); err != nil {
					return err
				}
			}
		}
		return s.log.Add(tx, actor, action, "department", d.ID, d.Name+": "+strings.Join(members, ", "))
	})
	return d.ID, err
}

// current is the revision in force at t. The list is in order of release and
// effective dates never go backwards, so the last match wins.
func current(revs []Revision, t time.Time) (Revision, bool) {
	for i := len(revs) - 1; i >= 0; i-- {
		if !revs[i].EffectiveFrom.After(t) {
			return revs[i], true
		}
	}
	return Revision{}, false
}

func (s *Service) revs(tx *store.Tx, itemID int64) []Revision {
	return s.revisions.List(tx, func(r Revision) bool { return r.ItemID == itemID })
}

// openChange finds the change order that has the item in work.
func (s *Service) openChange(tx *store.Tx, itemID int64) (Change, bool) {
	for _, l := range s.lines.List(tx, func(l Line) bool { return l.ItemID == itemID }) {
		if c, err := s.changes.Get(tx, l.ChangeID); err == nil && c.Open() {
			return c, true
		}
	}
	return Change{}, false
}

// storeFile keeps the bytes once and returns their description.
func (s *Service) storeFile(tx *store.Tx, name string, data []byte) (File, error) {
	sum := sha256.Sum256(data)
	f := File{FileName: name, SHA: hex.EncodeToString(sum[:]), Size: int64(len(data))}
	b, ok := s.blobs.First(tx, func(b Blob) bool { return b.SHA == f.SHA })
	if !ok {
		b = Blob{SHA: f.SHA, Data: data}
		if err := s.blobs.Insert(tx, &b); err != nil {
			return File{}, err
		}
	}
	f.BlobID = b.ID
	return f, nil
}

// dropFile deletes a blob that nothing refers to any more.
func (s *Service) dropFile(tx *store.Tx, blobID int64) error {
	if blobID == 0 ||
		s.lines.Count(tx, func(l Line) bool { return l.BlobID == blobID }) > 0 ||
		s.revisions.Count(tx, func(r Revision) bool { return r.BlobID == blobID }) > 0 {
		return nil
	}
	return s.blobs.Delete(tx, blobID)
}

// NewItem describes an item to add. Rev is set when the item was released
// before this system was used.
type NewItem struct {
	Item
	Rev      string
	FileName string
	Data     []byte
}

func (s *Service) addItem(tx *store.Tx, actor string, in *NewItem) error {
	if strings.ContainsAny(in.Number, "/?#%") {
		return fault.Invalid("number", "The number is part of web addresses, so it cannot contain / ? # or %%.")
	}
	if _, taken := s.items.First(tx, func(x Item) bool { return same(x.Number, in.Number) }); taken {
		return fault.Invalid("number", "Number %s is already used.", in.Number)
	}
	if in.Rev == "" && len(in.Data) > 0 {
		return fault.Invalid("rev", "A file needs a released revision. Leave the file out for a new item and add it to the change order.")
	}
	in.ObsoleteFrom, in.ObsoleteBy = time.Time{}, 0
	if err := s.items.Insert(tx, &in.Item); err != nil {
		return err
	}
	detail := in.Label() + ", not released yet"
	if in.Rev != "" {
		r := Revision{ItemID: in.ID, Label: in.Rev, EffectiveFrom: Day(s.now()), Note: "State taken over at the start", By: actor}
		if len(in.Data) > 0 {
			var err error
			if r.File, err = s.storeFile(tx, in.FileName, in.Data); err != nil {
				return err
			}
		}
		if err := s.revisions.Insert(tx, &r); err != nil {
			return err
		}
		detail = in.Label() + ", taken over with revision " + in.Rev
	}
	return s.log.Add(tx, actor, "created", "item", in.ID, detail)
}

// AddItem adds one item.
func (s *Service) AddItem(actor string, in NewItem) (int64, error) {
	err := s.db.Update(func(tx *store.Tx) error { return s.addItem(tx, actor, &in) })
	return in.ID, err
}

// ImportItems adds all items or none. A fault names the line.
func (s *Service) ImportItems(actor string, list []NewItem) error {
	return s.db.Update(func(tx *store.Tx) error {
		for i := range list {
			if err := s.addItem(tx, actor, &list[i]); err != nil {
				if f, ok := fault.As(err); ok {
					return fault.Invalid("text", "Line %d: %s", i+1, f.Error())
				}
				return err
			}
		}
		return nil
	})
}

// EditItem changes data that is not under revision control.
func (s *Service) EditItem(actor string, in Item) error {
	return s.db.Update(func(tx *store.Tx) error {
		old, err := s.items.Get(tx, in.ID)
		if err != nil {
			return err
		}
		if old.Kind == Assembly && in.Kind != Assembly && s.bom.Count(tx, func(l BOMLine) bool { return l.ParentID == in.ID }) > 0 {
			return fault.Invalid("kind", "This item has a parts list, so it must stay an assembly.")
		}
		in.Meta, in.Number, in.ObsoleteFrom, in.ObsoleteBy = old.Meta, old.Number, old.ObsoleteFrom, old.ObsoleteBy
		if err := s.items.Update(tx, &in); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "changed", "item", in.ID, in.Label())
	})
}

// AddPlace records where a controlled print is kept.
func (s *Service) AddPlace(actor string, itemID int64, name string) error {
	return s.db.Update(func(tx *store.Tx) error {
		if _, err := s.items.Get(tx, itemID); err != nil {
			return err
		}
		if _, taken := s.places.First(tx, func(p Place) bool { return p.ItemID == itemID && same(p.Name, name) }); taken {
			return fault.Invalid("name", "%s is already on the list.", name)
		}
		if err := s.places.Insert(tx, &Place{ItemID: itemID, Name: name}); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "print added", "item", itemID, name)
	})
}

// RemovePlace takes a controlled print off the list and returns its item.
func (s *Service) RemovePlace(actor string, id int64) (int64, error) {
	var itemID int64
	err := s.db.Update(func(tx *store.Tx) error {
		p, err := s.places.Get(tx, id)
		if err != nil {
			return err
		}
		itemID = p.ItemID
		if err := s.places.Delete(tx, id); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "print removed", "item", itemID, p.Name)
	})
	return itemID, err
}

// baseline checks that the parts list may still be entered without a change
// order: only for a state taken over at the start, before the first change.
func (s *Service) baseline(tx *store.Tx, parentID int64) (Item, error) {
	p, err := s.items.Get(tx, parentID)
	if err != nil {
		return p, err
	}
	revs := s.revs(tx, parentID)
	if len(revs) != 1 || revs[0].ChangeID != 0 || p.Kind != Assembly || p.Ended() {
		return p, fault.Invalid("", "The parts list of %s can only be changed by a change order.", p.Number)
	}
	if c, open := s.openChange(tx, parentID); open {
		return p, fault.Invalid("", "%s is in work in %s. Change the parts list there.", p.Number, c.Number)
	}
	return p, nil
}

// AddBaselineLine enters a line of a parts list that existed before.
func (s *Service) AddBaselineLine(actor string, parentID int64, childNumber string, qty float64, position string) error {
	return s.db.Update(func(tx *store.Tx) error {
		p, err := s.baseline(tx, parentID)
		if err != nil {
			return err
		}
		child, ok := s.items.First(tx, func(x Item) bool { return same(x.Number, childNumber) })
		if !ok {
			return fault.Invalid("child", "There is no item %s.", childNumber)
		}
		if len(s.revs(tx, child.ID)) == 0 || child.Ended() {
			return fault.Invalid("child", "%s is not released.", child.Number)
		}
		if qty <= 0 {
			return fault.Invalid("qty", "The quantity must be more than zero.")
		}
		l := BOMLine{ParentID: parentID, ChildID: child.ID, Qty: qty, Position: position, From: Day(s.now())}
		g := s.finalBOM(tx)
		if _, exists := g[parentID][child.ID]; exists {
			return fault.Invalid("child", "%s is already in this parts list.", child.Number)
		}
		g.set(parentID, child.ID, l)
		if g.loops(parentID) {
			return fault.Invalid("child", "%s contains %s, so this would be a loop.", child.Number, p.Number)
		}
		if err := s.bom.Insert(tx, &l); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "parts list taken over", "item", parentID, child.Number+" × "+number(qty))
	})
}

// RemoveBaselineLine corrects a parts list that was entered wrongly.
func (s *Service) RemoveBaselineLine(actor string, lineID int64) (int64, error) {
	var parentID int64
	err := s.db.Update(func(tx *store.Tx) error {
		l, err := s.bom.Get(tx, lineID)
		if err != nil {
			return err
		}
		parentID = l.ParentID
		if _, err := s.baseline(tx, parentID); err != nil {
			return err
		}
		if !l.To.IsZero() {
			return fault.Invalid("", "This line has already ended.")
		}
		child, err := s.items.Get(tx, l.ChildID)
		if err != nil {
			return err
		}
		if err := s.bom.Delete(tx, lineID); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "parts list corrected", "item", parentID, "removed "+child.Number)
	})
	return parentID, err
}

// RaiseRequest records a problem with an item.
func (s *Service) RaiseRequest(actor, number, problem, proposal string) (int64, error) {
	r := Request{Problem: problem, Proposal: proposal, By: actor, Status: RequestOpen}
	err := s.db.Update(func(tx *store.Tx) error {
		item, ok := s.items.First(tx, func(x Item) bool { return same(x.Number, number) })
		if !ok {
			return fault.Invalid("number", "There is no item %s.", number)
		}
		r.ItemID = item.ID
		if err := s.requests.Insert(tx, &r); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "created", "request", r.ID, item.Number+": "+problem)
	})
	return r.ID, err
}

func (s *Service) openRequest(tx *store.Tx, id int64) (Request, error) {
	r, err := s.requests.Get(tx, id)
	if err == nil && r.Status != RequestOpen {
		return r, fault.Invalid("", "This request was already answered by %s.", r.AnsweredBy)
	}
	return r, err
}

// AcceptRequest links the request to a draft, or starts a new draft when
// changeID is zero. It returns the change.
func (s *Service) AcceptRequest(actor string, id, changeID int64) (int64, error) {
	err := s.db.Update(func(tx *store.Tx) error {
		r, err := s.openRequest(tx, id)
		if err != nil {
			return err
		}
		var c Change
		if changeID == 0 {
			title := []rune(r.Problem)
			c = Change{Title: string(title[:min(100, len(title))]), Reason: ReasonDefect, Description: strings.TrimSpace(r.Problem + "\n" + r.Proposal)}
			if err := s.insertChange(tx, actor, &c); err != nil {
				return err
			}
			changeID = c.ID
		} else if c, err = s.changes.Get(tx, changeID); err != nil {
			return err
		} else if !c.Open() {
			return fault.Invalid("change_id", "%s is no longer open.", c.Number)
		}
		r.Status, r.ChangeID, r.AnsweredBy, r.AnsweredAt = RequestAccepted, changeID, actor, s.now().UTC()
		if err := s.requests.Update(tx, &r); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "accepted", "request", id, "into "+c.Number)
	})
	return changeID, err
}

// DeclineRequest answers a request with a reason.
func (s *Service) DeclineRequest(actor string, id int64, answer string) error {
	if answer == "" {
		return fault.Invalid("answer", "Say why. The person who raised it will read this.")
	}
	return s.db.Update(func(tx *store.Tx) error {
		r, err := s.openRequest(tx, id)
		if err != nil {
			return err
		}
		r.Status, r.Answer, r.AnsweredBy, r.AnsweredAt = RequestDeclined, answer, actor, s.now().UTC()
		if err := s.requests.Update(tx, &r); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "declined", "request", id, answer)
	})
}
