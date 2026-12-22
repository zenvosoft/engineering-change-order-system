package domain

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"zenvosoft.com/engineering-change-order-system/internal/platform/fault"
	"zenvosoft.com/engineering-change-order-system/internal/platform/store"
)

func (s *Service) insertChange(tx *store.Tx, actor string, c *Change) error {
	prefix := fmt.Sprintf("ECO-%d-", s.now().Local().Year())
	n := s.changes.Count(tx, func(x Change) bool { return strings.HasPrefix(x.Number, prefix) }) + 1
	c.Number, c.Status, c.CreatedBy = fmt.Sprintf("%s%04d", prefix, n), Draft, actor
	if err := s.changes.Insert(tx, c); err != nil {
		return err
	}
	return s.log.Add(tx, actor, "created", "change", c.ID, c.Number+" "+c.Title)
}

// draft loads a change for editing and notes who had a hand in it.
func (s *Service) draft(tx *store.Tx, actor string, id int64) (Change, error) {
	c, err := s.changes.Get(tx, id)
	if err != nil {
		return c, err
	}
	if c.Status != Draft {
		return c, fault.Invalid("", "%s is not a draft, so its content cannot be changed.", c.Number)
	}
	if !c.Wrote(actor) {
		c.Editors = append(slices.Clone(c.Editors), actor)
		err = s.changes.Update(tx, &c)
	}
	return c, err
}

// SaveChange adds a draft when in.ID is zero and changes its head otherwise.
func (s *Service) SaveChange(actor string, in Change) (int64, error) {
	err := s.db.Update(func(tx *store.Tx) error {
		if in.ID == 0 {
			return s.insertChange(tx, actor, &in)
		}
		c, err := s.draft(tx, actor, in.ID)
		if err != nil {
			return err
		}
		c.Title, c.Reason, c.Urgent, c.Description = in.Title, in.Reason, in.Urgent, in.Description
		c.OneOffCost, c.Saving, c.AnnualQty, c.Departments = in.OneOffCost, in.Saving, in.AnnualQty, in.Departments
		if err := s.changes.Update(tx, &c); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "changed", "change", c.ID, c.Title)
	})
	return in.ID, err
}

// AddLine puts an item into a draft. It proposes the next revision.
func (s *Service) AddLine(actor string, changeID int64, number, action string) (int64, error) {
	var l Line
	err := s.db.Update(func(tx *store.Tx) error {
		c, err := s.draft(tx, actor, changeID)
		if err != nil {
			return err
		}
		item, ok := s.items.First(tx, func(x Item) bool { return same(x.Number, number) })
		if !ok {
			return fault.Invalid("number", "There is no item %s. Add it under Parts and drawings first.", number)
		}
		if item.Ended() {
			return fault.Invalid("number", "%s is obsolete.", item.Number)
		}
		if other, open := s.openChange(tx, item.ID); open {
			return fault.Invalid("number", "%s is already in work in %s. Two open changes of one item would overwrite each other.", item.Number, other.Number)
		}
		l = Line{ChangeID: c.ID, ItemID: item.ID, Action: action, Fits: true}
		revs := s.revs(tx, item.ID)
		if len(revs) > 0 {
			l.FromRev = revs[len(revs)-1].Label
		}
		switch {
		case action == Release && len(revs) > 0:
			return fault.Invalid("action", "%s is already released with revision %s. Choose next revision.", item.Number, l.FromRev)
		case action != Release && len(revs) == 0:
			return fault.Invalid("action", "%s was never released. Choose first release.", item.Number)
		case action == Release:
			l.NewRev = s.rules(tx).FirstRev
		case action == Revise:
			l.NewRev = NextRev(l.FromRev)
		}
		if err := s.lines.Insert(tx, &l); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "item added", "change", c.ID, item.Number+": "+l.ActionText())
	})
	return l.ID, err
}

// EditLine changes a line. data nil keeps the present file.
func (s *Service) EditLine(actor string, in Line, data []byte) error {
	return s.db.Update(func(tx *store.Tx) error {
		l, err := s.lines.Get(tx, in.ID)
		if err != nil {
			return err
		}
		c, err := s.draft(tx, actor, l.ChangeID)
		if err != nil {
			return err
		}
		if l.Action != Obsolete {
			if in.NewRev == "" {
				return fault.Invalid("new_rev", "Enter the new revision.")
			}
			for _, r := range s.revs(tx, l.ItemID) {
				if same(r.Label, in.NewRev) {
					return fault.Invalid("new_rev", "Revision %s was already used on %s.", r.Label, r.EffectiveFrom.Local().Format("2 Jan 2006"))
				}
			}
			l.NewRev = in.NewRev
		}
		if in.StockQty > 0 && in.Stock == "" {
			return fault.Invalid("stock", "Say what happens to the old pieces.")
		}
		l.Fits, l.What, l.StockQty, l.Stock, l.ReworkCost = in.Fits, in.What, in.StockQty, in.Stock, in.ReworkCost
		oldBlob := l.BlobID
		if data != nil {
			if l.Action == Obsolete {
				return fault.Invalid("file", "An obsolete item needs no new file.")
			}
			if l.File, err = s.storeFile(tx, in.FileName, data); err != nil {
				return err
			}
		}
		if err := s.lines.Update(tx, &l); err != nil {
			return err
		}
		if oldBlob != l.BlobID {
			if err := s.dropFile(tx, oldBlob); err != nil {
				return err
			}
		}
		item, err := s.items.Get(tx, l.ItemID)
		if err != nil {
			return err
		}
		detail := item.Number + ": " + l.ActionText()
		if data != nil {
			detail += ", file " + l.FileName + " " + l.ShortSHA()
		}
		return s.log.Add(tx, actor, "item changed", "change", c.ID, detail)
	})
}

// RemoveLine takes an item with its parts list edits out of a draft.
func (s *Service) RemoveLine(actor string, id int64) (int64, error) {
	var changeID int64
	err := s.db.Update(func(tx *store.Tx) error {
		l, err := s.lines.Get(tx, id)
		if err != nil {
			return err
		}
		changeID = l.ChangeID
		if _, err := s.draft(tx, actor, changeID); err != nil {
			return err
		}
		item, err := s.items.Get(tx, l.ItemID)
		if err != nil {
			return err
		}
		for _, e := range s.edits.List(tx, func(e BOMEdit) bool { return e.ChangeID == changeID && e.ParentID == l.ItemID }) {
			if err := s.edits.Delete(tx, e.ID); err != nil {
				return err
			}
		}
		if err := s.lines.Delete(tx, id); err != nil {
			return err
		}
		if err := s.dropFile(tx, l.BlobID); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "item removed", "change", changeID, item.Number)
	})
	return changeID, err
}

// AddEdit plans a change of a parts list. The parent must be in the change.
func (s *Service) AddEdit(actor string, changeID int64, parentID int64, kind, childNumber string, qty float64, position string) error {
	return s.db.Update(func(tx *store.Tx) error {
		c, err := s.draft(tx, actor, changeID)
		if err != nil {
			return err
		}
		line, ok := s.lines.First(tx, func(l Line) bool { return l.ChangeID == changeID && l.ItemID == parentID })
		if !ok || line.Action == Obsolete {
			return fault.Invalid("parent_id", "Choose an assembly that gets a new revision in this change.")
		}
		parent, err := s.items.Get(tx, parentID)
		if err != nil {
			return err
		}
		if parent.Kind != Assembly {
			return fault.Invalid("parent_id", "%s is not an assembly.", parent.Number)
		}
		child, ok := s.items.First(tx, func(x Item) bool { return same(x.Number, childNumber) })
		if !ok {
			return fault.Invalid("child", "There is no item %s.", childNumber)
		}
		if _, twice := s.edits.First(tx, func(e BOMEdit) bool {
			return e.ChangeID == changeID && e.ParentID == parentID && e.ChildID == child.ID
		}); twice {
			return fault.Invalid("child", "%s is already changed in this parts list.", child.Number)
		}
		_, exists := s.finalBOM(tx)[parentID][child.ID]
		switch {
		case kind == BOMAdd && exists:
			return fault.Invalid("child", "%s is already in the parts list of %s. Choose new quantity.", child.Number, parent.Number)
		case kind != BOMAdd && !exists:
			return fault.Invalid("child", "%s is not in the parts list of %s.", child.Number, parent.Number)
		case kind != BOMRemove && qty <= 0:
			return fault.Invalid("qty", "Enter the quantity.")
		case kind == BOMRemove:
			qty, position = 0, ""
		}
		e := BOMEdit{ChangeID: changeID, ParentID: parentID, Kind: kind, ChildID: child.ID, Qty: qty, Position: position}
		g := s.planned(tx, changeID)
		apply(g, e)
		if g.loops(parentID) {
			return fault.Invalid("child", "%s contains %s, so this would be a loop.", child.Number, parent.Number)
		}
		if err := s.edits.Insert(tx, &e); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "parts list planned", "change", c.ID, parent.Number+": "+kind+" "+child.Number+" "+number(qty))
	})
}

// RemoveEdit deletes a planned change of a parts list.
func (s *Service) RemoveEdit(actor string, id int64) (int64, error) {
	var changeID int64
	err := s.db.Update(func(tx *store.Tx) error {
		e, err := s.edits.Get(tx, id)
		if err != nil {
			return err
		}
		changeID = e.ChangeID
		if _, err := s.draft(tx, actor, changeID); err != nil {
			return err
		}
		if err := s.edits.Delete(tx, id); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "parts list plan removed", "change", changeID, "")
	})
	return changeID, err
}

func apply(g graph, e BOMEdit) {
	if e.Kind == BOMRemove {
		delete(g[e.ParentID], e.ChildID)
		return
	}
	g.set(e.ParentID, e.ChildID, BOMLine{ParentID: e.ParentID, ChildID: e.ChildID, Qty: e.Qty, Position: e.Position})
}

// planned is the final parts list state with the edits of one change applied.
func (s *Service) planned(tx *store.Tx, changeID int64) graph {
	g := s.finalBOM(tx)
	for _, e := range s.edits.List(tx, func(e BOMEdit) bool { return e.ChangeID == changeID }) {
		apply(g, e)
	}
	return g
}

// Problem is something that stops a change from being submitted or released.
type Problem struct {
	Item string
	Text string
}

// problems checks the whole change against the released state. It runs for the
// draft page, at submission and again at release.
func (s *Service) problems(tx *store.Tx, c Change) ([]Problem, error) {
	var out []Problem
	rules := s.rules(tx)
	lines := s.lines.List(tx, func(l Line) bool { return l.ChangeID == c.ID })
	if len(lines) == 0 {
		return []Problem{{"", "Add at least one affected item."}}, nil
	}
	byItem := map[int64]Line{}
	for _, l := range lines {
		byItem[l.ItemID] = l
	}
	g := s.planned(tx, c.ID)
	edited := map[int64]bool{}
	for _, e := range s.edits.List(tx, func(e BOMEdit) bool { return e.ChangeID == c.ID }) {
		edited[e.ParentID] = true
	}
	for _, l := range lines {
		item, err := s.items.Get(tx, l.ItemID)
		if err != nil {
			return nil, err
		}
		add := func(format string, a ...any) { out = append(out, Problem{item.Number, fmt.Sprintf(format, a...)}) }
		revs := s.revs(tx, l.ItemID)
		last := ""
		if len(revs) > 0 {
			last = revs[len(revs)-1].Label
		}
		if last != l.FromRev {
			add("was prepared from revision %q, but %q is released now.", l.FromRev, last)
		}
		if l.What == "" {
			add("say what changes, from what to what.")
		}
		if l.Action != Obsolete && l.NewRev == "" {
			add("enter the new revision.")
		}
		if l.Action != Obsolete && rules.NeedFile && l.BlobID == 0 {
			add("the new drawing file is missing.")
		}
		if l.Action == Revise && !l.Fits && rules.NewNumber {
			add("old and new pieces are not interchangeable, so the new design needs its own part number.")
		}
		if l.StockQty > 0 && l.Stock == "" {
			add("decide what happens to the old pieces.")
		}
		if l.Action == Obsolete {
			for parentID, children := range g {
				if _, used := children[l.ItemID]; !used {
					continue
				}
				parent, err := s.items.Get(tx, parentID)
				if err != nil {
					return nil, err
				}
				if !parent.Ended() && byItem[parentID].Action != Obsolete {
					add("is still in the parts list of %s. Remove it there in this change.", parent.Number)
				}
			}
			continue
		}
		if g.loops(l.ItemID) {
			add("the parts list contains the assembly itself.")
		}
		if l.Action != Release && !edited[l.ItemID] {
			continue
		}
		if item.Kind == Assembly && len(g[l.ItemID]) == 0 {
			add("the parts list is empty.")
		}
		for childID := range g[l.ItemID] {
			child, err := s.items.Get(tx, childID)
			if err != nil {
				return nil, err
			}
			switch {
			case child.Ended() || byItem[childID].Action == Obsolete:
				add("the parts list contains %s, which is obsolete.", child.Number)
			case len(s.revs(tx, childID)) == 0 && byItem[childID].Action != Release:
				add("the parts list contains %s, which is not released. Add it to this change.", child.Number)
			}
		}
	}
	slices.SortStableFunc(out, func(a, b Problem) int { return strings.Compare(a.Item+" "+a.Text, b.Item+" "+b.Text) })
	return out, nil
}

func (s *Service) mustBeReady(tx *store.Tx, c Change) error {
	list, err := s.problems(tx, c)
	if err != nil || len(list) == 0 {
		return err
	}
	return fault.Invalid("", "%s", strings.TrimSpace(list[0].Item+": "+list[0].Text)+more(len(list)-1))
}

func more(n int) string {
	if n == 0 {
		return ""
	}
	return fmt.Sprintf(" (%d more on the page)", n)
}

// Submit freezes the draft and asks the departments.
func (s *Service) Submit(actor string, id int64) error {
	return s.db.Update(func(tx *store.Tx) error {
		c, err := s.changes.Get(tx, id)
		if err != nil {
			return err
		}
		if c.Status != Draft {
			return fault.Invalid("", "%s was already submitted.", c.Number)
		}
		if err := s.mustBeReady(tx, c); err != nil {
			return err
		}
		now := s.now().UTC()
		c.Status, c.Round, c.SubmitBy, c.SubmitAt = InReview, c.Round+1, actor, now
		if c.FirstAt.IsZero() {
			c.FirstAt = now
		}
		asked := 0
		for _, d := range s.departments.List(tx, func(d Department) bool { return d.Active && (d.Required || slices.Contains(c.Departments, d.ID)) }) {
			able := 0
			for _, name := range s.memberNames(tx, d.ID) {
				if !c.Wrote(name) {
					able++
				}
			}
			if able == 0 {
				return fault.Invalid("", "Nobody can decide for %s. It needs a member who did not work on this change.", d.Name)
			}
			if err := s.reviews.Insert(tx, &Review{ChangeID: id, Round: c.Round, DepartmentID: d.ID}); err != nil {
				return err
			}
			asked++
		}
		if asked == 0 {
			return fault.Invalid("", "No department would review this change. An administrator must set up departments first.")
		}
		if err := s.changes.Update(tx, &c); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "submitted", "change", id, fmt.Sprintf("Round %d, %d departments", c.Round, asked))
	})
}

func (s *Service) round(tx *store.Tx, c Change) []Review {
	return s.reviews.List(tx, func(r Review) bool { return r.ChangeID == c.ID && r.Round == c.Round })
}

// endRound marks reviews without a decision.
func (s *Service) endRound(tx *store.Tx, c Change) error {
	for _, r := range s.round(tx, c) {
		if r.Decision == "" && !r.Ended {
			r.Ended = true
			if err := s.reviews.Update(tx, &r); err != nil {
				return err
			}
		}
	}
	return nil
}

// Decide records the decision of a department. The last approval approves the
// change. One rejection sends it back to draft.
func (s *Service) Decide(actor string, reviewID int64, decision, note string) (int64, error) {
	var changeID int64
	err := s.db.Update(func(tx *store.Tx) error {
		r, err := s.reviews.Get(tx, reviewID)
		if err != nil {
			return err
		}
		c, err := s.changes.Get(tx, r.ChangeID)
		if err != nil {
			return err
		}
		changeID = c.ID
		d, err := s.departments.Get(tx, r.DepartmentID)
		if err != nil {
			return err
		}
		if c.Status != InReview || r.Round != c.Round || r.Decision != "" {
			return fault.Invalid("", "This review is no longer open.")
		}
		if !slices.Contains(s.memberNames(tx, d.ID), actor) {
			return fault.Denied("Only members of %s can decide this review.", d.Name)
		}
		if c.Wrote(actor) {
			return fault.Denied("You wrote, changed or submitted this change, so another person must review it.")
		}
		if decision == No && note == "" {
			return fault.Invalid("note", "Say what must be changed.")
		}
		now := s.now().UTC()
		r.Decision, r.By, r.Note, r.DecidedAt = decision, actor, note, now
		if err := s.reviews.Update(tx, &r); err != nil {
			return err
		}
		if err := s.log.Add(tx, actor, decision, "change", c.ID, strings.TrimSpace("for "+d.Name+". "+note)); err != nil {
			return err
		}
		if decision == No {
			c.Status = Draft
			if err := s.endRound(tx, c); err != nil {
				return err
			}
			return s.changes.Update(tx, &c)
		}
		for _, x := range s.round(tx, c) {
			if x.Decision != Yes {
				return nil
			}
		}
		c.Status, c.ApprovedAt = Approved, now
		return s.changes.Update(tx, &c)
	})
	return changeID, err
}

// Recall takes a change back into draft. All approvals of the round are lost.
func (s *Service) Recall(actor string, id int64, note string) error {
	if note == "" {
		return fault.Invalid("note", "Say why. The approvals given so far are lost.")
	}
	return s.db.Update(func(tx *store.Tx) error {
		c, err := s.changes.Get(tx, id)
		if err != nil {
			return err
		}
		if c.Status != InReview && c.Status != Approved {
			return fault.Invalid("", "Only a change in review or approved can be taken back.")
		}
		if err := s.endRound(tx, c); err != nil {
			return err
		}
		c.Status, c.ApprovedAt = Draft, time.Time{}
		if err := s.changes.Update(tx, &c); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "taken back", "change", id, note)
	})
}

// Cancel ends a change that was not released.
func (s *Service) Cancel(actor string, id int64, note string) error {
	if note == "" {
		return fault.Invalid("note", "Say why the change is cancelled.")
	}
	return s.db.Update(func(tx *store.Tx) error {
		c, err := s.changes.Get(tx, id)
		if err != nil {
			return err
		}
		if !c.Open() {
			return fault.Invalid("", "%s is %s and cannot be cancelled. Undo it with a new change.", c.Number, strings.ToLower(c.StatusText()))
		}
		if err := s.endRound(tx, c); err != nil {
			return err
		}
		c.Status, c.EndedAt, c.EndedBy, c.EndNote = Cancelled, s.now().UTC(), actor, note
		if err := s.changes.Update(tx, &c); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "cancelled", "change", id, note)
	})
}

// Release makes the new revisions and parts lists valid from a day on and
// creates the tasks for old pieces and prints.
func (s *Service) Release(actor string, id int64, effective time.Time, effectNote string) error {
	return s.db.Update(func(tx *store.Tx) error {
		c, err := s.changes.Get(tx, id)
		if err != nil {
			return err
		}
		if c.Status != Approved {
			return fault.Invalid("", "Only an approved change can be released.")
		}
		if err := s.mustBeReady(tx, c); err != nil {
			return err
		}
		effective = Day(effective)
		if effective.Before(Day(s.now())) {
			return fault.Invalid("effective", "The change cannot take effect in the past.")
		}
		lines := s.lines.List(tx, func(l Line) bool { return l.ChangeID == id })
		g := s.planned(tx, id)
		inChange := map[int64]bool{}
		for _, l := range lines {
			inChange[l.ItemID] = true
		}
		for _, l := range lines {
			item, err := s.items.Get(tx, l.ItemID)
			if err != nil {
				return err
			}
			l.UnitCost = item.UnitCost
			if err := s.lines.Update(tx, &l); err != nil {
				return err
			}
			if err := s.releaseLine(tx, actor, c, l, item, effective); err != nil {
				return err
			}
			if l.Action == Obsolete {
				continue
			}
			for childID := range g[l.ItemID] {
				if revs := s.revs(tx, childID); !inChange[childID] && len(revs) > 0 && revs[0].EffectiveFrom.After(effective) {
					child, err := s.items.Get(tx, childID)
					if err != nil {
						return err
					}
					return fault.Invalid("effective", "%s in the parts list of %s is valid from %s only.", child.Number, item.Number, revs[0].EffectiveFrom.Local().Format("2 Jan 2006"))
				}
			}
		}
		for _, e := range s.edits.List(tx, func(e BOMEdit) bool { return e.ChangeID == id }) {
			if err := s.releaseEdit(tx, e, effective); err != nil {
				return err
			}
		}
		if c.Cost, err = s.cost(tx, c); err != nil {
			return err
		}
		c.Status, c.ReleasedAt, c.ReleasedBy, c.Effective, c.EffectNote = Released, s.now().UTC(), actor, effective, effectNote
		if err := s.changes.Update(tx, &c); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "released", "change", id, strings.TrimSpace("valid from "+effective.Format("2 Jan 2006")+" "+effectNote))
	})
}

func (s *Service) releaseLine(tx *store.Tx, actor string, c Change, l Line, item Item, effective time.Time) error {
	revs := s.revs(tx, l.ItemID)
	if len(revs) > 0 {
		if last := revs[len(revs)-1]; last.EffectiveFrom.After(effective) {
			return fault.Invalid("effective", "%s revision %s takes effect on %s. This change cannot come before it.", item.Number, last.Label, last.EffectiveFrom.Local().Format("2 Jan 2006"))
		}
	}
	from, print := "", ""
	if l.Action == Obsolete {
		item.ObsoleteFrom, item.ObsoleteBy = effective, c.ID
		if err := s.items.Update(tx, &item); err != nil {
			return err
		}
		from, print = l.FromRev, "Remove the print of "+item.Number+" revision "+l.FromRev+" at "
	} else {
		r := Revision{ItemID: l.ItemID, Label: l.NewRev, ChangeID: c.ID, EffectiveFrom: effective, Note: l.What, By: actor, File: l.File}
		if err := s.revisions.Insert(tx, &r); err != nil {
			return err
		}
		from, print = l.FromRev, "Exchange the print of "+item.Number+" for revision "+l.NewRev+" at "
	}
	if err := s.log.Add(tx, actor, "released", "item", l.ItemID, c.Number+": "+l.ActionText()); err != nil {
		return err
	}
	var texts []string
	if l.StockQty > 0 && l.Stock != UseUp {
		texts = append(texts, l.StockText()+": "+number(l.StockQty)+" "+item.Unit+" of "+item.Number+" revision "+from)
	}
	for _, p := range s.places.List(tx, func(p Place) bool { return p.ItemID == l.ItemID }) {
		texts = append(texts, print+p.Name)
	}
	for _, text := range texts {
		if err := s.tasks.Insert(tx, &Task{ChangeID: c.ID, Text: text, Due: effective}); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) releaseEdit(tx *store.Tx, e BOMEdit, effective time.Time) error {
	position := e.Position
	if e.Kind != BOMAdd {
		old, ok := s.bom.First(tx, func(l BOMLine) bool { return l.ParentID == e.ParentID && l.ChildID == e.ChildID && l.To.IsZero() })
		if !ok {
			return fault.Invalid("", "A parts list line that this change edits no longer exists.")
		}
		old.To, old.RemovedBy = effective, e.ChangeID
		if err := s.bom.Update(tx, &old); err != nil {
			return err
		}
		if position == "" {
			position = old.Position
		}
	}
	if e.Kind == BOMRemove {
		return nil
	}
	return s.bom.Insert(tx, &BOMLine{ParentID: e.ParentID, ChildID: e.ChildID, Qty: e.Qty, Position: position, From: effective, AddedBy: e.ChangeID})
}

// cost of the change = one-off cost + cost of the old pieces.
func (s *Service) cost(tx *store.Tx, c Change) (float64, error) {
	total := c.OneOffCost
	for _, l := range s.lines.List(tx, func(l Line) bool { return l.ChangeID == c.ID }) {
		item, err := s.items.Get(tx, l.ItemID)
		if err != nil {
			return 0, err
		}
		total += l.Cost(item.UnitCost)
	}
	return total, nil
}

// AddTask plans work outside the drawing office.
func (s *Service) AddTask(actor string, t Task) error {
	return s.db.Update(func(tx *store.Tx) error {
		c, err := s.changes.Get(tx, t.ChangeID)
		if err != nil {
			return err
		}
		if c.Status == Closed || c.Status == Cancelled {
			return fault.Invalid("", "%s is %s.", c.Number, c.Status)
		}
		if t.DepartmentID != 0 {
			if _, err := s.departments.Get(tx, t.DepartmentID); err != nil {
				return fault.Invalid("department_id", "Choose a department from the list.")
			}
		}
		t.DoneBy, t.DoneAt = "", time.Time{}
		if err := s.tasks.Insert(tx, &t); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "task added", "change", c.ID, t.Text)
	})
}

func (s *Service) openTask(tx *store.Tx, id int64) (Task, Change, error) {
	t, err := s.tasks.Get(tx, id)
	if err != nil {
		return t, Change{}, err
	}
	c, err := s.changes.Get(tx, t.ChangeID)
	if err == nil && t.Done() {
		err = fault.Invalid("", "This task was already done by %s.", t.DoneBy)
	}
	return t, c, err
}

// FinishTask records that a task is done.
func (s *Service) FinishTask(actor string, id int64, note string) (int64, error) {
	var changeID int64
	err := s.db.Update(func(tx *store.Tx) error {
		t, c, err := s.openTask(tx, id)
		if err != nil {
			return err
		}
		changeID = c.ID
		if c.Status != Released {
			return fault.Invalid("", "%s is not released yet. Nothing may be changed on the shop floor before that.", c.Number)
		}
		t.DoneBy, t.DoneAt, t.Note = actor, s.now().UTC(), note
		if err := s.tasks.Update(tx, &t); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "task done", "change", c.ID, strings.TrimSpace(t.Text+" "+note))
	})
	return changeID, err
}

// RemoveTask deletes a task that is not needed.
func (s *Service) RemoveTask(actor string, id int64) (int64, error) {
	var changeID int64
	err := s.db.Update(func(tx *store.Tx) error {
		t, c, err := s.openTask(tx, id)
		if err != nil {
			return err
		}
		changeID = c.ID
		if c.Status == Closed || c.Status == Cancelled {
			return fault.Invalid("", "%s is %s.", c.Number, c.Status)
		}
		if err := s.tasks.Delete(tx, id); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "task removed", "change", c.ID, t.Text)
	})
	return changeID, err
}

// Close ends a released change once it is in force and all tasks are done.
func (s *Service) Close(actor string, id int64) error {
	return s.db.Update(func(tx *store.Tx) error {
		c, err := s.changes.Get(tx, id)
		if err != nil {
			return err
		}
		if c.Status != Released {
			return fault.Invalid("", "Only a released change can be closed.")
		}
		if c.Effective.After(s.now()) {
			return fault.Invalid("", "%s takes effect on %s. Close it after that.", c.Number, c.Effective.Local().Format("2 Jan 2006"))
		}
		if n := s.tasks.Count(tx, func(t Task) bool { return t.ChangeID == id && !t.Done() }); n > 0 {
			return fault.Invalid("", "%d tasks are still open.", n)
		}
		c.Status, c.EndedAt, c.EndedBy = Closed, s.now().UTC(), actor
		if err := s.changes.Update(tx, &c); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "closed", "change", id, "")
	})
}
