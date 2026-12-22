package domain

import (
	"sort"
	"strconv"
	"time"

	"zenvosoft.com/engineering-change-order-system/internal/platform/store"
)

// graph maps parent to child to line. A child appears once in a parts list.
type graph map[int64]map[int64]BOMLine

func (g graph) set(parent, child int64, l BOMLine) {
	if g[parent] == nil {
		g[parent] = map[int64]BOMLine{}
	}
	g[parent][child] = l
}

// loops reports whether start contains itself at any depth.
func (g graph) loops(start int64) bool {
	seen := map[int64]bool{}
	var walk func(id int64) bool
	walk = func(id int64) bool {
		for child := range g[id] {
			if child == start {
				return true
			}
			if !seen[child] {
				seen[child] = true
				if walk(child) {
					return true
				}
			}
		}
		return false
	}
	return walk(start)
}

// finalBOM is the state after every released change has taken effect.
func (s *Service) finalBOM(tx *store.Tx) graph {
	g := graph{}
	for _, l := range s.bom.List(tx, func(l BOMLine) bool { return l.To.IsZero() }) {
		g.set(l.ParentID, l.ChildID, l)
	}
	return g
}

// BOMRow is a line of a parts list.
type BOMRow struct {
	Line  BOMLine
	Item  Item // the child in a parts list, the parent in a where-used list
	Rev   string
	Level int
}

// Cost of the line at the present unit cost.
func (r BOMRow) Cost() float64 { return r.Line.Qty * r.Item.UnitCost }

func (s *Service) revAt(tx *store.Tx, itemID int64, t time.Time) string {
	r, _ := current(s.revs(tx, itemID), t)
	return r.Label
}

func (s *Service) partsList(tx *store.Tx, parentID int64, t time.Time) ([]BOMRow, error) {
	var out []BOMRow
	for _, l := range s.bom.List(tx, func(l BOMLine) bool { return l.ParentID == parentID && l.ValidAt(t) }) {
		child, err := s.items.Get(tx, l.ChildID)
		if err != nil {
			return nil, err
		}
		out = append(out, BOMRow{Line: l, Item: child, Rev: s.revAt(tx, child.ID, t), Level: 1})
	}
	sort.SliceStable(out, func(i, j int) bool { return posLess(out[i].Line.Position, out[j].Line.Position) })
	return out, nil
}

// posLess sorts 9 before 10.
func posLess(a, b string) bool {
	x, errX := strconv.Atoi(a)
	y, errY := strconv.Atoi(b)
	if errX == nil && errY == nil {
		return x < y
	}
	return a < b
}

// whereUsed lists all assemblies that contain the item, directly (level 1) or
// through others. Lines that start later are included, because a change must
// respect them too. An assembly is listed once, at its lowest level.
func (s *Service) whereUsed(tx *store.Tx, itemID int64, t time.Time) ([]BOMRow, error) {
	parents := map[int64][]BOMLine{}
	for _, l := range s.bom.List(tx, func(l BOMLine) bool { return l.To.IsZero() || (l.To.After(t) && l.To.After(l.From)) }) {
		parents[l.ChildID] = append(parents[l.ChildID], l)
	}
	var out []BOMRow
	seen := map[int64]bool{itemID: true}
	level := []int64{itemID}
	for depth := 1; len(level) > 0; depth++ {
		var next []int64
		for _, id := range level {
			for _, l := range parents[id] {
				if seen[l.ParentID] {
					continue
				}
				seen[l.ParentID] = true
				p, err := s.items.Get(tx, l.ParentID)
				if err != nil {
					return nil, err
				}
				if p.ObsoleteAt(t) {
					continue
				}
				out = append(out, BOMRow{Line: l, Item: p, Rev: s.revAt(tx, p.ID, t), Level: depth})
				next = append(next, p.ID)
			}
		}
		level = next
	}
	return out, nil
}

func number(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }
