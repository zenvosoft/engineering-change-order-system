package domain

import (
	"strings"
	"testing"
	"time"

	"zenvosoft.com/engineering-change-order-system/internal/platform/audit"
	"zenvosoft.com/engineering-change-order-system/internal/platform/store"
)

func TestNextRev(t *testing.T) {
	for in, want := range map[string]string{
		"A": "B", "H": "J", "N": "P", "Y": "AA", "AY": "BA", "YY": "AAA", "1": "2", "09": "10", "99": "100", "": "", "-": "", "I": "",
	} {
		if got := NextRev(in); got != want {
			t.Errorf("NextRev(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestPayback(t *testing.T) {
	annual, months := payback(1200, 0.5, 4800)
	if annual != 2400 || months != 6 {
		t.Errorf("got %v a year and %v months, want 2400 and 6", annual, months)
	}
	if _, months := payback(1200, -1, 100); months != 0 {
		t.Errorf("a loss never pays back, got %v months", months)
	}
}

func setup(t *testing.T) *Service {
	t.Helper()
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	s := New(db, audit.New(db))
	if err := db.Load(); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestChange(t *testing.T) {
	s := setup(t)
	clock := time.Date(2026, 3, 2, 10, 0, 0, 0, time.Local)
	s.now = func() time.Time { return clock }
	id := func(id int64, err error) int64 {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	must := func(err error) { t.Helper(); id(0, err) }
	refuse := func(err error, want string) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("got %v, want a refusal with %q", err, want)
		}
	}
	id(s.SaveDepartment("boss", Department{Name: "Quality", Required: true}, []string{"ann", "quinn"}))
	pump := id(s.AddItem("ann", NewItem{Item: Item{Number: "P-1", Kind: Assembly}, Rev: "A"}))
	seal := id(s.AddItem("ann", NewItem{Item: Item{Number: "S-1", Kind: Part, UnitCost: 2}, Rev: "A"}))
	next := id(s.AddItem("ann", NewItem{Item: Item{Number: "S-2", Kind: Part}}))
	must(s.AddBaselineLine("ann", pump, "S-1", 4, "10"))
	refuse(s.AddBaselineLine("ann", pump, "S-2", 1, ""), "not released")
	refuse(s.AddBaselineLine("ann", pump, "P-1", 1, ""), "loop")

	c := id(s.SaveChange("ann", Change{Title: "New seal", Reason: ReasonDefect}))
	fill := func(number, action string, stock float64) int64 {
		l := id(s.AddLine("ann", c, number, action))
		rev := map[string]string{Revise: "B", Release: "A"}[action]
		var data []byte
		if action != Obsolete {
			data = []byte("drawing " + number)
		}
		must(s.EditLine("ann", Line{Meta: store.Meta{ID: l}, NewRev: rev, Fits: true, What: "seal", StockQty: stock, Stock: Scrap, File: File{FileName: "d.pdf"}}, data))
		return l
	}
	fill("S-1", Obsolete, 50)
	refuse(s.Submit("ann", c), "still in the parts list of P-1")
	fill("P-1", Revise, 0)
	must(s.AddEdit("ann", c, pump, BOMRemove, "S-1", 0, ""))
	must(s.AddEdit("ann", c, pump, BOMAdd, "S-2", 4, "10"))
	refuse(s.Submit("ann", c), "S-2, which is not released")
	fill("S-2", Release, 0)
	must(s.Submit("ann", c))
	v, err := s.Change(c, "quinn")
	must(err)
	if v.Cost != 100 || !v.Reviews[0].Mine {
		t.Fatalf("cost %v (want 100), quinn can decide: %v", v.Cost, v.Reviews[0].Mine)
	}
	_, err = s.Decide("ann", v.Reviews[0].ID, Yes, "")
	refuse(err, "another person")
	id(s.Decide("quinn", v.Reviews[0].ID, Yes, ""))
	refuse(s.Release("ann", c, clock.AddDate(0, 0, -1), ""), "past")
	must(s.Release("ann", c, clock.AddDate(0, 0, 7), ""))

	// Until the day of effect the old state is in force.
	parts := func() string {
		x, err := s.Item(pump, time.Time{})
		must(err)
		if len(x.Parts) != 1 {
			t.Fatalf("%d parts, want 1", len(x.Parts))
		}
		return x.Current.Label + " " + x.Parts[0].Item.Number
	}
	if got := parts(); got != "A S-1" {
		t.Errorf("before the day of effect: %s", got)
	}
	refuse(s.Close("ann", c), "takes effect")
	clock = clock.AddDate(0, 0, 7)
	if got := parts(); got != "B S-2" {
		t.Errorf("after the day of effect: %s", got)
	}
	old, err := s.Item(seal, time.Time{})
	must(err)
	if old.State() == "" || !old.Item.ObsoleteAt(clock) || len(old.Used) != 0 {
		t.Errorf("S-1 should be obsolete and unused, got %+v", old.Used)
	}
	if x, err := s.Item(next, time.Time{}); err != nil || len(x.Used) != 1 {
		t.Errorf("S-2 should be used in P-1: %v", err)
	}
	refuse(s.Close("ann", c), "1 tasks")
}

func TestRejectAndConflict(t *testing.T) {
	s := setup(t)
	if _, err := s.SaveDepartment("boss", Department{Name: "Quality", Required: true}, []string{"quinn"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddItem("ann", NewItem{Item: Item{Number: "S-1", Kind: Part}, Rev: "A"}); err != nil {
		t.Fatal(err)
	}
	a, _ := s.SaveChange("ann", Change{Title: "one"})
	b, _ := s.SaveChange("ann", Change{Title: "two"})
	l, err := s.AddLine("ann", a, "s-1", Revise)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddLine("ann", b, "S-1", Revise); err == nil {
		t.Error("two open changes took the same item")
	}
	in := Line{Meta: store.Meta{ID: l}, NewRev: "B", What: "bore 8 to 9", File: File{FileName: "d"}}
	if err := s.EditLine("ann", in, []byte("x")); err != nil {
		t.Fatal(err)
	}
	if err := s.Submit("ann", a); err == nil || !strings.Contains(err.Error(), "own part number") {
		t.Errorf("a part that does not fit was accepted: %v", err)
	}
	in.Fits = true
	if err := s.EditLine("ann", in, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.Submit("ann", a); err != nil {
		t.Fatal(err)
	}
	v, _ := s.Change(a, "quinn")
	if _, err := s.Decide("quinn", v.Reviews[0].ID, No, ""); err == nil {
		t.Error("a rejection without a reason was accepted")
	}
	if _, err := s.Decide("quinn", v.Reviews[0].ID, No, "tolerance missing"); err != nil {
		t.Fatal(err)
	}
	if v, _ = s.Change(a, "ann"); v.Change.Status != Draft || len(v.Earlier) != 1 || v.Lines[0].BlobID == 0 {
		t.Errorf("after the rejection: %s, %d earlier decisions", v.Change.Status, len(v.Earlier))
	}
}
