package handlers

import (
	"encoding/csv"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"zenvosoft.com/engineering-change-order-system/internal/domain"
	"zenvosoft.com/engineering-change-order-system/internal/platform/web"
)

var kindOptions = []web.Option{{Value: domain.Part, Label: "Part"}, {Value: domain.Assembly, Label: "Assembly"}, {Value: domain.Document, Label: "Document"}}

var itemStates = []web.Option{
	{Value: "released", Label: "Released"}, {Value: "new", Label: "Not released"}, {Value: "work", Label: "In a change order"}, {Value: "obsolete", Label: "Obsolete"},
}

func (h *handler) itemList(c *web.Ctx) error {
	f := queryForm(c, "q", "kind", "state")
	rows, err := h.svc.Items(f.Get("q"), f.Get("kind"), f.Get("state"))
	if err != nil {
		return err
	}
	items, pager := web.Paginate(c, rows, 50)
	return c.Render("items", "Parts and drawings", struct {
		F             *web.Form
		Kinds, States []web.Option
		Rows          []domain.ItemRow
		Pager         web.Pager
		Export        string
	}{f, kindOptions, itemStates, items, pager, "/items.csv?" + c.R.URL.RawQuery})
}

func (h *handler) itemCSV(c *web.Ctx) error {
	list, err := h.svc.Items(c.Query("q"), c.Query("kind"), c.Query("state"))
	if err != nil {
		return err
	}
	rows := make([][]string, 0, len(list))
	for _, r := range list {
		i := r.Item
		rows = append(rows, []string{i.Number, i.Title, i.KindText(), r.State(), r.Current.Label, web.FormatDate(r.Current.EffectiveFrom), r.Next.Label,
			web.FormatDate(r.Next.EffectiveFrom), r.Open.Number, i.Unit, web.FormatFloat(i.UnitCost), web.FormatDate(i.ObsoleteFrom)})
	}
	return c.CSV("items.csv", []string{"Number", "Title", "Kind", "State", "Revision", "Valid from", "Next revision", "Next valid from", "In change", "Unit", "Unit cost", "Obsolete from"}, rows)
}

type itemForm struct {
	F     *web.Form
	ID    int64
	Kinds []web.Option
}

func (h *handler) itemNew(c *web.Ctx) error {
	return c.Render("item_form", "Add item", itemForm{web.NewForm(map[string]string{"unit": "pcs", "kind": domain.Part}), 0, kindOptions})
}

func readItem(f *web.Form) domain.Item {
	return domain.Item{Title: f.Text("title", "Title", 120, true), Kind: f.Choice("kind", "Kind", kindOptions, true), Bought: f.Bool("bought"),
		Unit: f.Text("unit", "Unit", 10, true), UnitCost: f.Float("unit_cost", "Unit cost", 0, 1e9, false)}
}

func (h *handler) itemAdd(c *web.Ctx) error {
	f := c.Form()
	in := domain.NewItem{Item: readItem(f), Rev: f.Text("rev", "Revision", 10, false)}
	in.Number = f.Text("number", "Number", 50, true)
	var err error
	if in.FileName, in.Data, err = upload(c); err != nil {
		return err
	}
	if f.OK() {
		id, err := h.svc.AddItem(c.Actor(), in)
		if err == nil {
			return c.Redirect(itemPath(id), "ok", "Item added.")
		}
		if !f.Absorb(err) {
			return err
		}
	}
	return c.RenderInvalid("item_form", "Add item", itemForm{f, 0, kindOptions})
}

func (h *handler) itemEdit(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	v, err := h.svc.Item(id, time.Time{})
	if err != nil {
		return err
	}
	i := v.Item
	return c.Render("item_form", "Edit "+i.Number, itemForm{web.NewForm(map[string]string{"title": i.Title, "kind": i.Kind, "bought": web.Checked(i.Bought),
		"unit": i.Unit, "unit_cost": web.FormatFloat(i.UnitCost)}), id, kindOptions})
}

func (h *handler) itemSave(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	f := c.Form()
	in := readItem(f)
	in.ID = id
	if f.OK() {
		err := h.svc.EditItem(c.Actor(), in)
		if err == nil {
			return c.Redirect(itemPath(id), "ok", "Item saved.")
		}
		if !f.Absorb(err) {
			return err
		}
	}
	return c.RenderInvalid("item_form", "Edit item", itemForm{f, id, kindOptions})
}

func (h *handler) importForm(c *web.Ctx) error {
	return c.Render("import", "Import items", web.NewForm(nil))
}

// parseItems reads lines of number, title, kind, revision, unit, unit cost,
// split by tab, semicolon or comma.
func parseItems(text string) ([]domain.NewItem, error) {
	first, _, _ := strings.Cut(text, "\n")
	r := csv.NewReader(strings.NewReader(text))
	r.Comma, r.FieldsPerRecord, r.TrimLeadingSpace = ',', -1, true
	for _, sep := range "\t;" {
		if strings.ContainsRune(first, sep) {
			r.Comma = sep
			break
		}
	}
	var out []domain.NewItem
	for {
		rec, err := r.Read()
		if err == io.EOF {
			return out, nil
		}
		if err != nil {
			return nil, fmt.Errorf("The text cannot be read as a table: %w.", err)
		}
		n := len(out) + 1
		for len(rec) < 6 {
			rec = append(rec, "")
		}
		for i := range rec {
			rec[i] = strings.TrimSpace(rec[i])
		}
		x := domain.NewItem{Item: domain.Item{Number: rec[0], Title: rec[1], Kind: strings.ToLower(rec[2]), Unit: rec[4]}, Rev: rec[3]}
		if x.Kind == "bought" {
			x.Kind, x.Bought = domain.Part, true
		}
		if x.Unit == "" {
			x.Unit = "pcs"
		}
		switch {
		case x.Number == "" || x.Title == "":
			return nil, fmt.Errorf("Line %d needs a number and a title.", n)
		case utf8.RuneCountInString(x.Number) > 50 || utf8.RuneCountInString(x.Title) > 120 || utf8.RuneCountInString(x.Rev) > 10 || utf8.RuneCountInString(x.Unit) > 10:
			return nil, fmt.Errorf("Line %d has a text that is too long.", n)
		case x.Kind != domain.Part && x.Kind != domain.Assembly && x.Kind != domain.Document:
			return nil, fmt.Errorf("Line %d: the kind must be part, bought, assembly or document.", n)
		}
		if rec[5] != "" {
			x.UnitCost, err = strconv.ParseFloat(strings.Replace(rec[5], ",", ".", 1), 64)
			if err != nil || math.IsNaN(x.UnitCost) || x.UnitCost < 0 || x.UnitCost > 1e9 {
				return nil, fmt.Errorf("Line %d: the unit cost %q is not a number.", n, rec[5])
			}
		}
		out = append(out, x)
	}
}

func (h *handler) importItems(c *web.Ctx) error {
	f := c.Form()
	list, err := parseItems(f.Values.Get("text"))
	switch {
	case err != nil:
		f.Fail("text", err.Error())
	case len(list) == 0:
		f.Fail("text", "Paste at least one line.")
	}
	if f.OK() {
		err := h.svc.ImportItems(c.Actor(), list)
		if err == nil {
			return c.Redirect("/items", "ok", fmt.Sprintf("%d items added.", len(list)))
		}
		if !f.Absorb(err) {
			return err
		}
	}
	return c.RenderInvalid("import", "Import items", f)
}

func (h *handler) item(c *web.Ctx) (domain.ItemView, *web.Form, error) {
	id, err := c.PathID()
	if err != nil {
		return domain.ItemView{}, nil, err
	}
	f := queryForm(c, "at")
	v, err := h.svc.Item(id, f.Date("at", "Day", false))
	return v, f, err
}

func (h *handler) itemShow(c *web.Ctx) error {
	v, f, err := h.item(c)
	if err != nil {
		return err
	}
	return c.Render("item", v.Item.Label(), struct {
		domain.ItemView
		F *web.Form
	}{v, f})
}

func (h *handler) partsCSV(c *web.Ctx) error {
	v, _, err := h.item(c)
	if err != nil {
		return err
	}
	rows := make([][]string, 0, len(v.Parts))
	for _, p := range v.Parts {
		rows = append(rows, []string{p.Line.Position, p.Item.Number, p.Item.Title, p.Rev, web.FormatFloat(p.Line.Qty), p.Item.Unit, web.FormatFloat(p.Item.UnitCost), web.FormatDate(p.Line.From)})
	}
	return c.CSV("parts-list.csv", []string{"Position", "Number", "Title", "Revision", "Quantity", "Unit", "Unit cost", "Valid from"}, rows)
}

func (h *handler) placeAdd(c *web.Ctx) error {
	return post(c, "Print added to the list.", func(id int64, f *web.Form) (string, error) {
		name := f.Text("name", "Place", 80, true)
		if !f.OK() {
			return "", formFault(f)
		}
		return itemPath(id), h.svc.AddPlace(c.Actor(), id, name)
	})
}

func (h *handler) placeRemove(c *web.Ctx) error {
	return post(c, "Print removed from the list.", func(id int64, _ *web.Form) (string, error) {
		itemID, err := h.svc.RemovePlace(c.Actor(), id)
		return itemPath(itemID), err
	})
}

func (h *handler) partAdd(c *web.Ctx) error {
	return post(c, "Line added.", func(id int64, f *web.Form) (string, error) {
		child, qty, pos := f.Text("child", "Number", 50, true), f.Float("qty", "Quantity", 0, 1e6, true), f.Text("position", "Position", 10, false)
		if !f.OK() {
			return "", formFault(f)
		}
		return itemPath(id), h.svc.AddBaselineLine(c.Actor(), id, child, qty, pos)
	})
}

func (h *handler) partRemove(c *web.Ctx) error {
	return post(c, "Line removed.", func(id int64, _ *web.Form) (string, error) {
		itemID, err := h.svc.RemoveBaselineLine(c.Actor(), id)
		return itemPath(itemID), err
	})
}

func (h *handler) revisionFile(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	name, data, err := h.svc.RevisionFile(id)
	if err != nil {
		return err
	}
	return attachment(c, name, data)
}

var requestStates = []web.Option{
	{Value: domain.RequestOpen, Label: "Open"}, {Value: domain.RequestAccepted, Label: "Accepted"}, {Value: domain.RequestDeclined, Label: "Declined"},
}

func (h *handler) requestList(c *web.Ctx) error {
	f := queryForm(c, "q", "status")
	rows, err := h.svc.Requests(f.Get("status"), f.Get("q"))
	if err != nil {
		return err
	}
	items, pager := web.Paginate(c, rows, 50)
	return c.Render("requests", "Requests", struct {
		F      *web.Form
		States []web.Option
		Rows   []domain.RequestRow
		Pager  web.Pager
	}{f, requestStates, items, pager})
}

func (h *handler) requestNew(c *web.Ctx) error {
	return c.Render("request_form", "New request", web.NewForm(map[string]string{"number": c.Query("item")}))
}

func (h *handler) requestAdd(c *web.Ctx) error {
	f := c.Form()
	number, problem, proposal := f.Text("number", "Item number", 50, true), f.Text("problem", "Problem", 500, true), f.Text("proposal", "Proposal", 500, false)
	if f.OK() {
		id, err := h.svc.RaiseRequest(c.Actor(), number, problem, proposal)
		if err == nil {
			return c.Redirect(fmt.Sprintf("/requests/%d", id), "ok", "Request sent to the change engineers.")
		}
		if !f.Absorb(err) {
			return err
		}
	}
	return c.RenderInvalid("request_form", "New request", f)
}

func (h *handler) requestShow(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	row, open, err := h.svc.Request(id)
	if err != nil {
		return err
	}
	var options []web.Option
	for _, x := range open {
		options = append(options, web.Option{Value: web.IDString(x.ID), Label: x.Number + " " + x.Title})
	}
	return c.Render("request", "Request "+web.IDString(id), struct {
		F    *web.Form
		R    domain.RequestRow
		Open []web.Option
	}{web.NewForm(nil), row, options})
}

func (h *handler) requestAccept(c *web.Ctx) error {
	return post(c, "Request accepted.", func(id int64, f *web.Form) (string, error) {
		changeID := f.ID("change_id", "Change order", false)
		if !f.OK() {
			return "", formFault(f)
		}
		changeID, err := h.svc.AcceptRequest(c.Actor(), id, changeID)
		return changePath(changeID), err
	})
}

func (h *handler) requestDecline(c *web.Ctx) error {
	return post(c, "Request declined.", func(id int64, f *web.Form) (string, error) {
		answer := f.Text("answer", "Answer", 500, false)
		if !f.OK() {
			return "", formFault(f)
		}
		return fmt.Sprintf("/requests/%d", id), h.svc.DeclineRequest(c.Actor(), id, answer)
	})
}
