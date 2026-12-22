package handlers

import (
	"fmt"
	"slices"
	"strings"

	"zenvosoft.com/engineering-change-order-system/internal/domain"
	"zenvosoft.com/engineering-change-order-system/internal/platform/web"
)

var changeStates = []web.Option{
	{Value: "open", Label: "Not released"}, {Value: domain.Draft, Label: "Draft"}, {Value: domain.InReview, Label: "In review"}, {Value: domain.Approved, Label: "Approved, not released"},
	{Value: domain.Released, Label: "Released"}, {Value: domain.Closed, Label: "Closed"}, {Value: domain.Cancelled, Label: "Cancelled"},
}

func reasonOptions() []web.Option {
	var out []web.Option
	for _, r := range domain.Reasons {
		out = append(out, web.Option{Value: r[0], Label: r[1]})
	}
	return out
}

func changeFilter(f *web.Form) domain.ChangeFilter {
	return domain.ChangeFilter{Search: f.Get("q"), Status: f.Get("status"), Reason: f.Get("reason")}
}

func (h *handler) changeList(c *web.Ctx) error {
	f := queryForm(c, "q", "status", "reason")
	rows, err := h.svc.Changes(changeFilter(f))
	if err != nil {
		return err
	}
	items, pager := web.Paginate(c, rows, 50)
	return c.Render("changes", "Change orders", struct {
		F               *web.Form
		States, Reasons []web.Option
		Rows            []domain.ChangeRow
		Pager           web.Pager
		Export          string
	}{f, changeStates, reasonOptions(), items, pager, "/changes.csv?" + c.R.URL.RawQuery})
}

func (h *handler) changeCSV(c *web.Ctx) error {
	list, err := h.svc.Changes(changeFilter(queryForm(c, "q", "status", "reason")))
	if err != nil {
		return err
	}
	rows := make([][]string, 0, len(list))
	for _, r := range list {
		x := r.Change
		rows = append(rows, []string{x.Number, x.Title, x.ReasonText(), x.StatusText(), strings.Join(r.Items, " "), x.CreatedBy, fmt.Sprint(x.Round), web.FormatDateTime(x.FirstAt),
			web.FormatDateTime(x.ApprovedAt), web.FormatDateTime(x.ReleasedAt), web.FormatDate(x.Effective), x.EffectNote, web.FormatFloat(x.Cost), fmt.Sprintf("%d/%d", r.Done, r.Tasks)})
	}
	return c.CSV("changes.csv", []string{"Number", "Title", "Reason", "State", "Items", "Created by", "Rounds", "First submitted", "Approved", "Released", "Valid from", "Valid from serial or lot",
		"Cost at release", "Tasks done"}, rows)
}

type changeForm struct {
	F        *web.Form
	ID       int64
	Reasons  []web.Option
	Boxes    []box
	Required []string
}

func (h *handler) changeForm(f *web.Form, id int64) (changeForm, error) {
	d := changeForm{F: f, ID: id, Reasons: reasonOptions()}
	list, err := h.svc.Departments(true)
	for _, x := range list {
		if x.Required {
			d.Required = append(d.Required, x.Name)
		} else {
			d.Boxes = append(d.Boxes, box{fmt.Sprintf("department_%d", x.ID), x.Name})
		}
	}
	return d, err
}

func (h *handler) changeNew(c *web.Ctx) error {
	d, err := h.changeForm(web.NewForm(nil), 0)
	if err != nil {
		return err
	}
	return c.Render("change_form", "New change order", d)
}

func (h *handler) change(c *web.Ctx) (domain.ChangeView, error) {
	id, err := c.PathID()
	if err != nil {
		return domain.ChangeView{}, err
	}
	return h.svc.Change(id, c.Actor())
}

func (h *handler) changeEdit(c *web.Ctx) error {
	v, err := h.change(c)
	if err != nil {
		return err
	}
	x := v.Change
	if x.Status != domain.Draft {
		return c.Redirect(changePath(x.ID), "error", "Only a draft can be edited.")
	}
	f := web.NewForm(map[string]string{"title": x.Title, "reason": x.Reason, "urgent": web.Checked(x.Urgent), "description": x.Description,
		"one_off_cost": web.FormatFloat(x.OneOffCost), "saving": web.FormatFloat(x.Saving), "annual_qty": fmt.Sprint(x.AnnualQty)})
	for _, id := range x.Departments {
		f.Values.Set(fmt.Sprintf("department_%d", id), "on")
	}
	d, err := h.changeForm(f, x.ID)
	if err != nil {
		return err
	}
	return c.Render("change_form", "Edit "+x.Number, d)
}

func (h *handler) changeSave(c *web.Ctx) error {
	f := c.Form()
	in := domain.Change{
		Title:       f.Text("title", "Title", 100, true),
		Reason:      f.Choice("reason", "Reason", reasonOptions(), true),
		Urgent:      f.Bool("urgent"),
		Description: f.Text("description", "Description", 4000, true),
		OneOffCost:  f.Float("one_off_cost", "One-off cost", 0, 1e9, false),
		Saving:      f.Float("saving", "Saving per piece", -1e6, 1e6, false),
		AnnualQty:   f.Int("annual_qty", "Pieces per year", 0, 1e9, false),
	}
	title := "New change order"
	if c.R.PathValue("id") != "" {
		id, err := c.PathID()
		if err != nil {
			return err
		}
		in.ID, title = id, "Edit change order"
	}
	d, err := h.changeForm(f, in.ID)
	if err != nil {
		return err
	}
	for _, b := range d.Boxes {
		var id int64
		if _, err := fmt.Sscanf(b.Name, "department_%d", &id); err == nil && f.Bool(b.Name) {
			in.Departments = append(in.Departments, id)
		}
	}
	if f.OK() {
		id, err := h.svc.SaveChange(c.Actor(), in)
		if err == nil {
			return c.Redirect(changePath(id), "ok", "Change order saved.")
		}
		if !f.Absorb(err) {
			return err
		}
	}
	return c.RenderInvalid("change_form", title, d)
}

var actionOptions = []web.Option{
	{Value: domain.Revise, Label: "Next revision"}, {Value: domain.Release, Label: "First release of a new item"}, {Value: domain.Obsolete, Label: "Make obsolete"},
}

var editOptions = []web.Option{{Value: domain.BOMAdd, Label: "Add"}, {Value: domain.BOMRemove, Label: "Remove"}, {Value: domain.BOMQty, Label: "New quantity"}}

func (h *handler) changeShow(c *web.Ctx) error {
	v, err := h.change(c)
	if err != nil {
		return err
	}
	var assemblies, departments []web.Option
	for _, l := range v.Lines {
		if l.Item.Kind == domain.Assembly && l.Action != domain.Obsolete {
			assemblies = append(assemblies, web.Option{Value: web.IDString(l.Item.ID), Label: l.Item.Label()})
		}
	}
	list, err := h.svc.Departments(true)
	if err != nil {
		return err
	}
	for _, d := range list {
		departments = append(departments, web.Option{Value: web.IDString(d.ID), Label: d.Name})
	}
	return c.Render("change", v.Change.Number+" "+v.Change.Title, struct {
		domain.ChangeView
		F           *web.Form
		Actions     []web.Option
		EditKinds   []web.Option
		Assemblies  []web.Option
		Departments []web.Option
	}{v, web.NewForm(nil), actionOptions, editOptions, assemblies, departments})
}

func (h *handler) lineAdd(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	f := c.Form()
	number, action := f.Text("number", "Item number", 50, true), f.Choice("action", "Action", actionOptions, true)
	if !f.OK() {
		return formFault(f)
	}
	line, err := h.svc.AddLine(c.Actor(), id, number, action)
	if err != nil {
		return err
	}
	return c.Redirect(fmt.Sprintf("/lines/%d/edit", line), "ok", "Item added. Now say what changes.")
}

var stockOptions = []web.Option{
	{Value: domain.UseUp, Label: "Use up"}, {Value: domain.Rework, Label: "Rework to the new state"}, {Value: domain.Scrap, Label: "Scrap"}, {Value: domain.Return, Label: "Return to supplier"},
}

type lineForm struct {
	F      *web.Form
	L      domain.LineView
	Change domain.Change
	Stocks []web.Option
}

func (h *handler) line(c *web.Ctx) (lineForm, error) {
	id, err := c.PathID()
	if err != nil {
		return lineForm{}, err
	}
	l, change, err := h.svc.Line(id)
	return lineForm{L: l, Change: change, Stocks: stockOptions}, err
}

func (h *handler) lineEdit(c *web.Ctx) error {
	d, err := h.line(c)
	if err != nil {
		return err
	}
	l := d.L
	d.F = web.NewForm(map[string]string{"new_rev": l.NewRev, "fits": web.Checked(l.Fits), "what": l.What, "stock": l.Stock,
		"stock_qty": web.FormatFloat(l.StockQty), "rework_cost": web.FormatFloat(l.ReworkCost)})
	return c.Render("line_form", l.Item.Number+" in "+d.Change.Number, d)
}

func (h *handler) lineSave(c *web.Ctx) error {
	d, err := h.line(c)
	if err != nil {
		return err
	}
	f := c.Form()
	d.F = f
	in := domain.Line{NewRev: f.Text("new_rev", "New revision", 10, false), Fits: f.Bool("fits"), What: f.Text("what", "What changes", 1000, true),
		StockQty: f.Float("stock_qty", "Old pieces", 0, 1e9, false), Stock: f.Choice("stock", "Old pieces", stockOptions, false),
		ReworkCost: f.Float("rework_cost", "Rework cost", 0, 1e6, false)}
	in.ID = d.L.ID
	name, data, err := upload(c)
	if err != nil {
		return err
	}
	in.FileName = name
	if f.OK() {
		err := h.svc.EditLine(c.Actor(), in, data)
		if err == nil {
			return c.Redirect(changePath(d.Change.ID), "ok", d.L.Item.Number+" saved.")
		}
		if !f.Absorb(err) {
			return err
		}
	}
	return c.RenderInvalid("line_form", d.L.Item.Number+" in "+d.Change.Number, d)
}

func (h *handler) lineRemove(c *web.Ctx) error {
	return post(c, "Item taken out of the change.", func(id int64, _ *web.Form) (string, error) {
		changeID, err := h.svc.RemoveLine(c.Actor(), id)
		return changePath(changeID), err
	})
}

func (h *handler) lineFile(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	name, data, err := h.svc.LineFile(id)
	if err != nil {
		return err
	}
	return attachment(c, name, data)
}

func (h *handler) editAdd(c *web.Ctx) error {
	return post(c, "Parts list change planned.", func(id int64, f *web.Form) (string, error) {
		parent, kind := f.ID("parent_id", "Assembly", true), f.Choice("kind", "Edit", editOptions, true)
		child, qty, pos := f.Text("child", "Part number", 50, true), f.Float("qty", "Quantity", 0, 1e6, false), f.Text("position", "Position", 10, false)
		if !f.OK() {
			return "", formFault(f)
		}
		return changePath(id), h.svc.AddEdit(c.Actor(), id, parent, kind, child, qty, pos)
	})
}

func (h *handler) editRemove(c *web.Ctx) error {
	return post(c, "Planned parts list change removed.", func(id int64, _ *web.Form) (string, error) {
		changeID, err := h.svc.RemoveEdit(c.Actor(), id)
		return changePath(changeID), err
	})
}

func (h *handler) submit(c *web.Ctx) error {
	return post(c, "Submitted. The departments can decide now.", func(id int64, _ *web.Form) (string, error) {
		return changePath(id), h.svc.Submit(c.Actor(), id)
	})
}

// withNote runs an action on a change that takes one text.
func withNote(c *web.Ctx, message string, do func(actor string, id int64, note string) error) error {
	return post(c, message, func(id int64, f *web.Form) (string, error) {
		note := f.Text("note", "Text", 500, false)
		if !f.OK() {
			return "", formFault(f)
		}
		return changePath(id), do(c.Actor(), id, note)
	})
}

func (h *handler) recall(c *web.Ctx) error {
	return withNote(c, "The change is a draft again.", h.svc.Recall)
}

func (h *handler) cancel(c *web.Ctx) error { return withNote(c, "Change cancelled.", h.svc.Cancel) }

func (h *handler) release(c *web.Ctx) error {
	return post(c, "Released. The tasks for old pieces and prints are on the list below.", func(id int64, f *web.Form) (string, error) {
		day, note := f.Date("effective", "Valid from", true), f.Text("effect_note", "Serial number or lot", 80, false)
		if !f.OK() {
			return "", formFault(f)
		}
		return changePath(id), h.svc.Release(c.Actor(), id, day, note)
	})
}

func (h *handler) close(c *web.Ctx) error {
	return post(c, "Change closed.", func(id int64, _ *web.Form) (string, error) {
		return changePath(id), h.svc.Close(c.Actor(), id)
	})
}

func (h *handler) decide(c *web.Ctx, decision, message string) error {
	return post(c, message, func(id int64, f *web.Form) (string, error) {
		note := f.Text("note", "Text", 500, false)
		if !f.OK() {
			return "", formFault(f)
		}
		changeID, err := h.svc.Decide(c.Actor(), id, decision, note)
		return changePath(changeID), err
	})
}

func (h *handler) approve(c *web.Ctx) error { return h.decide(c, domain.Yes, "Approval recorded.") }

func (h *handler) reject(c *web.Ctx) error {
	return h.decide(c, domain.No, "Rejected. The change is a draft again.")
}

var taskStates = []web.Option{{Value: "open", Label: "Open"}, {Value: "late", Label: "Late"}, {Value: "done", Label: "Done"}}

func (h *handler) taskList(c *web.Ctx) error {
	f := queryForm(c, "state", "department")
	state := f.Get("state")
	if !slices.ContainsFunc(taskStates, func(o web.Option) bool { return o.Value == state }) {
		state = "open"
		f.Values.Set("state", state)
	}
	rows, err := h.svc.Tasks(state, f.ID("department", "Department", false))
	if err != nil {
		return err
	}
	list, err := h.svc.Departments(true)
	if err != nil {
		return err
	}
	var departments []web.Option
	for _, d := range list {
		departments = append(departments, web.Option{Value: web.IDString(d.ID), Label: d.Name})
	}
	items, pager := web.Paginate(c, rows, 50)
	return c.Render("tasks", "Tasks", struct {
		F                   *web.Form
		States, Departments []web.Option
		Rows                []domain.TaskRow
		Pager               web.Pager
	}{f, taskStates, departments, items, pager})
}

func (h *handler) taskAdd(c *web.Ctx) error {
	return post(c, "Task added.", func(id int64, f *web.Form) (string, error) {
		t := domain.Task{ChangeID: id, Text: f.Text("text", "Task", 300, true), DepartmentID: f.ID("department_id", "Department", false), Due: f.Date("due", "Due", false)}
		if !f.OK() {
			return "", formFault(f)
		}
		return changePath(id), h.svc.AddTask(c.Actor(), t)
	})
}

func (h *handler) taskFinish(c *web.Ctx) error {
	return post(c, "Task done.", func(id int64, f *web.Form) (string, error) {
		note := f.Text("note", "Note", 300, false)
		if !f.OK() {
			return "", formFault(f)
		}
		changeID, err := h.svc.FinishTask(c.Actor(), id, note)
		return changePath(changeID), err
	})
}

func (h *handler) taskRemove(c *web.Ctx) error {
	return post(c, "Task removed.", func(id int64, _ *web.Form) (string, error) {
		changeID, err := h.svc.RemoveTask(c.Actor(), id)
		return changePath(changeID), err
	})
}
