// Package handlers connects HTTP routes to the change service.
package handlers

import (
	"fmt"
	"math"
	"mime"
	"path"
	"sort"
	"strings"
	"time"

	"zenvosoft.com/engineering-change-order-system/internal/domain"
	"zenvosoft.com/engineering-change-order-system/internal/platform/auth"
	"zenvosoft.com/engineering-change-order-system/internal/platform/fault"
	"zenvosoft.com/engineering-change-order-system/internal/platform/web"
)

type handler struct {
	svc   *domain.Service
	users *auth.Service
}

// Register adds every route of the application.
func Register(app *web.App, svc *domain.Service) {
	h := &handler{svc: svc, users: app.Auth}

	app.Page("GET /dashboard", auth.Viewer, h.overview)

	app.Page("GET /items", auth.Viewer, h.itemList)
	app.Page("GET /items.csv", auth.Viewer, h.itemCSV)
	app.Page("GET /items/new", auth.Supervisor, h.itemNew)
	app.Page("POST /items/new", auth.Supervisor, h.itemAdd)
	app.Page("GET /items/import", auth.Supervisor, h.importForm)
	app.Page("POST /items/import", auth.Supervisor, h.importItems)
	app.Page("GET /items/{id}", auth.Viewer, h.itemShow)
	app.Page("GET /items/{id}/parts.csv", auth.Viewer, h.partsCSV)
	app.Page("GET /items/{id}/edit", auth.Supervisor, h.itemEdit)
	app.Page("POST /items/{id}/edit", auth.Supervisor, h.itemSave)
	app.Page("POST /items/{id}/places", auth.Operator, h.placeAdd)
	app.Page("POST /places/{id}/remove", auth.Operator, h.placeRemove)
	app.Page("POST /items/{id}/parts", auth.Supervisor, h.partAdd)
	app.Page("POST /parts/{id}/remove", auth.Supervisor, h.partRemove)
	app.Page("GET /revisions/{id}/file", auth.Viewer, h.revisionFile)

	app.Page("GET /requests", auth.Viewer, h.requestList)
	app.Page("GET /requests/new", auth.Operator, h.requestNew)
	app.Page("POST /requests/new", auth.Operator, h.requestAdd)
	app.Page("GET /requests/{id}", auth.Viewer, h.requestShow)
	app.Page("POST /requests/{id}/accept", auth.Supervisor, h.requestAccept)
	app.Page("POST /requests/{id}/decline", auth.Supervisor, h.requestDecline)

	app.Page("GET /changes", auth.Viewer, h.changeList)
	app.Page("GET /changes.csv", auth.Viewer, h.changeCSV)
	app.Page("GET /changes/new", auth.Supervisor, h.changeNew)
	app.Page("POST /changes/new", auth.Supervisor, h.changeSave)
	app.Page("GET /changes/{id}", auth.Viewer, h.changeShow)
	app.Page("GET /changes/{id}/edit", auth.Supervisor, h.changeEdit)
	app.Page("POST /changes/{id}/edit", auth.Supervisor, h.changeSave)
	app.Page("POST /changes/{id}/lines", auth.Supervisor, h.lineAdd)
	app.Page("GET /lines/{id}/edit", auth.Supervisor, h.lineEdit)
	app.Page("POST /lines/{id}/edit", auth.Supervisor, h.lineSave)
	app.Page("POST /lines/{id}/remove", auth.Supervisor, h.lineRemove)
	app.Page("GET /lines/{id}/file", auth.Operator, h.lineFile)
	app.Page("POST /changes/{id}/edits", auth.Supervisor, h.editAdd)
	app.Page("POST /edits/{id}/remove", auth.Supervisor, h.editRemove)
	app.Page("POST /changes/{id}/submit", auth.Supervisor, h.submit)
	app.Page("POST /changes/{id}/recall", auth.Supervisor, h.recall)
	app.Page("POST /changes/{id}/release", auth.Supervisor, h.release)
	app.Page("POST /changes/{id}/cancel", auth.Supervisor, h.cancel)
	app.Page("POST /changes/{id}/close", auth.Supervisor, h.close)
	app.Page("POST /reviews/{id}/approve", auth.Operator, h.approve)
	app.Page("POST /reviews/{id}/reject", auth.Operator, h.reject)

	app.Page("GET /tasks", auth.Viewer, h.taskList)
	app.Page("POST /changes/{id}/tasks", auth.Supervisor, h.taskAdd)
	app.Page("POST /tasks/{id}/finish", auth.Operator, h.taskFinish)
	app.Page("POST /tasks/{id}/remove", auth.Supervisor, h.taskRemove)

	app.Page("GET /reports", auth.Viewer, h.reports)
	app.Page("GET /departments", auth.Admin, h.departmentList)
	app.Page("GET /departments/new", auth.Admin, h.departmentNew)
	app.Page("POST /departments/new", auth.Admin, h.departmentSave)
	app.Page("GET /departments/{id}/edit", auth.Admin, h.departmentEdit)
	app.Page("POST /departments/{id}/edit", auth.Admin, h.departmentSave)
	app.Page("GET /settings", auth.Admin, h.settingsForm)
	app.Page("POST /settings", auth.Admin, h.settingsSave)

	h.registerAPI(app)
}

func itemPath(id int64) string   { return fmt.Sprintf("/items/%d", id) }
func changePath(id int64) string { return fmt.Sprintf("/changes/%d", id) }

// formFault turns the errors of a small form into one message.
func formFault(f *web.Form) error {
	msgs := make([]string, 0, len(f.Errors))
	for _, m := range f.Errors {
		msgs = append(msgs, m)
	}
	sort.Strings(msgs)
	return fault.Invalid("", "%s", strings.Join(msgs, " "))
}

// post runs a button or a small form. do returns the page to go to.
func post(c *web.Ctx, message string, do func(id int64, f *web.Form) (string, error)) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	f := c.Form()
	next, err := do(id, f)
	if err != nil {
		return err
	}
	return c.Redirect(next, "ok", message)
}

func queryForm(c *web.Ctx, names ...string) *web.Form {
	values := make(map[string]string, len(names))
	for _, n := range names {
		values[n] = c.Query(n)
	}
	return web.NewForm(values)
}

// upload reads an optional file. data is nil when none was chosen.
func upload(c *web.Ctx) (name string, data []byte, err error) {
	if c.R.MultipartForm == nil || len(c.R.MultipartForm.File["file"]) == 0 {
		return "", nil, nil
	}
	name = c.R.MultipartForm.File["file"][0].Filename
	data, err = c.Upload("file")
	if err != nil || len(data) == 0 {
		return "", nil, err
	}
	name = path.Base(strings.ReplaceAll(name, `\`, "/"))
	if r := []rune(name); len(r) > 80 {
		name = string(r[len(r)-80:])
	}
	return name, data, nil
}

// attachment always downloads. A drawing file from a user is never shown
// inside the site, because it could contain a script.
func attachment(c *web.Ctx, name string, data []byte) error {
	disposition := mime.FormatMediaType("attachment", map[string]string{"filename": name})
	if disposition == "" {
		disposition = "attachment"
	}
	c.W.Header().Set("Content-Type", "application/octet-stream")
	c.W.Header().Set("Content-Disposition", disposition)
	c.W.Header().Set("Cache-Control", "no-store")
	_, _ = c.W.Write(data)
	return nil
}

func (h *handler) overview(c *web.Ctx) error {
	v, err := h.svc.Overview(c.Actor())
	if err != nil {
		return err
	}
	return c.Render("dashboard", "Overview", v)
}

type box struct{ Name, Label string }

func points(list []domain.Count, suffix string) []web.Point {
	out := make([]web.Point, 0, len(list))
	for _, x := range list {
		p := web.Point{Label: x.Label, Value: x.N}
		if suffix != "" {
			p.Text = web.FormatFloat(math.Round(x.N*10)/10) + suffix
		}
		out = append(out, p)
	}
	return out
}

func (h *handler) reports(c *web.Ctx) error {
	f := queryForm(c, "from", "to")
	from, to := f.Date("from", "From", false), f.Date("to", "To", false)
	if to.IsZero() {
		to = domain.Day(time.Now())
	}
	if from.IsZero() {
		from = to.AddDate(0, 0, -364)
	}
	if to.Before(from) {
		f.Fail("to", "The end date is before the start date.")
		to = from
	}
	f.Values.Set("from", web.FormatDate(from))
	f.Values.Set("to", web.FormatDate(to))
	r, err := h.svc.Report(from, to.AddDate(0, 0, 1))
	if err != nil {
		return err
	}
	return c.Render("reports", "Reports", struct {
		F       *web.Form
		R       domain.Report
		Reasons []web.Point
		Decide  []web.Point
		Items   []web.Point
	}{f, r, points(r.ByReason, ""), points(r.Decide, " days"), points(r.Items, "")})
}

func (h *handler) departmentList(c *web.Ctx) error {
	list, err := h.svc.Departments(false)
	if err != nil {
		return err
	}
	return c.Render("departments", "Departments", list)
}

type departmentForm struct {
	F     *web.Form
	ID    int64
	Boxes []box
}

func (h *handler) departmentForm(f *web.Form, id int64) (departmentForm, error) {
	d := departmentForm{F: f, ID: id}
	users, err := h.users.Users()
	for _, u := range users {
		if u.Active && u.Can(auth.Operator) {
			d.Boxes = append(d.Boxes, box{"user_" + u.Username, u.Name + " (" + u.Username + ")"})
		}
	}
	return d, err
}

func (h *handler) departmentNew(c *web.Ctx) error {
	d, err := h.departmentForm(web.NewForm(map[string]string{"required": "on", "active": "on"}), 0)
	if err != nil {
		return err
	}
	return c.Render("department_form", "Add department", d)
}

func (h *handler) departmentEdit(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	v, err := h.svc.Department(id)
	if err != nil {
		return err
	}
	f := web.NewForm(map[string]string{"name": v.Name, "required": web.Checked(v.Required), "active": web.Checked(v.Active)})
	for _, m := range v.Members {
		f.Values.Set("user_"+m, "on")
	}
	d, err := h.departmentForm(f, id)
	if err != nil {
		return err
	}
	return c.Render("department_form", "Edit "+v.Name, d)
}

func (h *handler) departmentSave(c *web.Ctx) error {
	f := c.Form()
	in := domain.Department{Name: f.Text("name", "Name", 60, true), Required: f.Bool("required"), Active: f.Bool("active")}
	title := "Add department"
	if c.R.PathValue("id") != "" {
		id, err := c.PathID()
		if err != nil {
			return err
		}
		in.ID, title = id, "Edit department"
	}
	d, err := h.departmentForm(f, in.ID)
	if err != nil {
		return err
	}
	var members []string
	for _, b := range d.Boxes {
		if f.Bool(b.Name) {
			members = append(members, strings.TrimPrefix(b.Name, "user_"))
		}
	}
	if f.OK() {
		_, err := h.svc.SaveDepartment(c.Actor(), in, members)
		if err == nil {
			return c.Redirect("/departments", "ok", "Department saved.")
		}
		if !f.Absorb(err) {
			return err
		}
	}
	return c.RenderInvalid("department_form", title, d)
}

func (h *handler) settingsForm(c *web.Ctx) error {
	v, err := h.svc.Settings()
	if err != nil {
		return err
	}
	return c.Render("settings", "Change rules", web.NewForm(map[string]string{"first_rev": v.FirstRev, "review_days": fmt.Sprint(v.ReviewDays),
		"new_number": web.Checked(v.NewNumber), "need_file": web.Checked(v.NeedFile)}))
}

func (h *handler) settingsSave(c *web.Ctx) error {
	f := c.Form()
	v := domain.Settings{FirstRev: f.Text("first_rev", "First revision", 10, true), ReviewDays: f.Int("review_days", "Days for a review", 1, 365, true),
		NewNumber: f.Bool("new_number"), NeedFile: f.Bool("need_file")}
	if !f.OK() {
		return c.RenderInvalid("settings", "Change rules", f)
	}
	if err := h.svc.SaveSettings(c.Actor(), v); err != nil {
		return err
	}
	return c.Redirect("/settings", "ok", "Change rules saved.")
}
