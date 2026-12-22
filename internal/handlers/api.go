package handlers

import (
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"zenvosoft.com/engineering-change-order-system/internal/domain"
	"zenvosoft.com/engineering-change-order-system/internal/platform/auth"
	"zenvosoft.com/engineering-change-order-system/internal/platform/fault"
	"zenvosoft.com/engineering-change-order-system/internal/platform/store"
	"zenvosoft.com/engineering-change-order-system/internal/platform/web"
)

func (h *handler) registerAPI(app *web.App) {
	app.API("GET /api/v1/items/{number}", auth.Viewer, h.apiItem)
	app.API("GET /api/v1/items/{number}/check", auth.Viewer, h.apiCheck)
	app.API("GET /api/v1/items/{number}/file", auth.Viewer, h.apiFile)
	app.API("GET /api/v1/changes", auth.Viewer, h.apiChanges)
	app.API("POST /api/v1/requests", auth.Operator, h.apiRequest)
}

const isoDay = "2006-01-02"

type revJSON struct {
	Revision  string `json:"revision"`
	ValidFrom string `json:"valid_from"`
	File      string `json:"file,omitempty"`
	SHA       string `json:"sha256,omitempty"`
}

// revision returns nil for "none", which becomes null.
func revision(r domain.Revision) *revJSON {
	if r.ID == 0 {
		return nil
	}
	return &revJSON{r.Label, r.EffectiveFrom.Local().Format(isoDay), r.FileName, r.SHA}
}

// apiItem returns the revision in force, the next one and the parts list, for
// an ERP or MES.
func (h *handler) apiItem(c *web.Ctx) error {
	v, err := h.svc.ItemByNumber(c.R.PathValue("number"))
	if err != nil {
		return err
	}
	type part struct {
		Position string  `json:"position"`
		Number   string  `json:"number"`
		Title    string  `json:"title"`
		Revision string  `json:"revision"`
		Qty      float64 `json:"quantity"`
		Unit     string  `json:"unit"`
	}
	parts := make([]part, 0, len(v.Parts))
	for _, p := range v.Parts {
		parts = append(parts, part{p.Line.Position, p.Item.Number, p.Item.Title, p.Rev, p.Line.Qty, p.Item.Unit})
	}
	out := map[string]any{"number": v.Item.Number, "title": v.Item.Title, "kind": v.Item.Kind, "state": strings.ToLower(v.State()),
		"current": revision(v.Current), "next": revision(v.Next), "open_change": v.Open.Number, "parts": parts}
	if v.Item.Ended() {
		out["obsolete_from"] = v.Item.ObsoleteFrom.Local().Format(isoDay)
	}
	return c.JSON(http.StatusOK, out)
}

// apiCheck answers whether a print may be used today, for a scanner at the
// machine.
func (h *handler) apiCheck(c *web.Ctx) error {
	rev := c.Query("rev")
	if rev == "" {
		return fault.Invalid("rev", "Send the revision on the print as rev.")
	}
	v, err := h.svc.ItemByNumber(c.R.PathValue("number"))
	if err != nil {
		return err
	}
	ok, reason := false, ""
	switch cur := v.Current; {
	case v.Item.ObsoleteAt(time.Now()):
		reason = v.Item.Number + " is obsolete."
	case cur.ID == 0:
		reason = v.Item.Number + " has no revision in force."
	case !strings.EqualFold(cur.Label, rev):
		reason = "Revision " + cur.Label + " is in force."
	default:
		ok = true
	}
	return c.JSON(http.StatusOK, map[string]any{"number": v.Item.Number, "revision": rev, "ok": ok, "reason": reason, "current": revision(v.Current), "next": revision(v.Next)})
}

func (h *handler) apiFile(c *web.Ctx) error {
	v, err := h.svc.ItemByNumber(c.R.PathValue("number"))
	if err != nil {
		return err
	}
	if v.State() != "Released" {
		return fault.Invalid("", "%s has no revision in force.", v.Item.Number)
	}
	if v.Current.BlobID == 0 {
		return store.ErrNotFound
	}
	name, data, err := h.svc.RevisionFile(v.Current.ID)
	if err != nil {
		return err
	}
	c.W.Header().Set("X-Item-Revision", v.Current.Label)
	return attachment(c, name, data)
}

// apiChanges lists released changes, oldest release first.
func (h *handler) apiChanges(c *web.Ctx) error {
	since := time.Unix(1, 0)
	if text := c.Query("since"); text != "" {
		var err error
		if since, err = time.Parse(time.RFC3339, text); err != nil {
			if since, err = time.ParseInLocation(isoDay, text, time.Local); err != nil {
				return fault.Invalid("since", "Send since as 2026-01-31 or 2026-01-31T08:00:00Z.")
			}
		}
	}
	rows, err := h.svc.Changes(domain.ChangeFilter{Since: since})
	if err != nil {
		return err
	}
	type line struct {
		Number string `json:"number"`
		Action string `json:"action"`
		From   string `json:"from_revision,omitempty"`
		To     string `json:"to_revision,omitempty"`
		Fits   *bool  `json:"interchangeable,omitempty"` // for a next revision only
		What   string `json:"what"`
		Stock  string `json:"old_pieces,omitempty"`
	}
	type change struct {
		Number     string    `json:"number"`
		Title      string    `json:"title"`
		Status     string    `json:"status"`
		ReleasedAt time.Time `json:"released_at"`
		ValidFrom  string    `json:"valid_from"`
		Serial     string    `json:"valid_from_serial,omitempty"`
		Items      []line    `json:"items"`
	}
	out := make([]change, 0, len(rows))
	for i := len(rows) - 1; i >= 0; i-- {
		v, err := h.svc.Change(rows[i].Change.ID, c.Actor())
		if err != nil {
			return err
		}
		x := v.Change
		row := change{x.Number, x.Title, x.Status, x.ReleasedAt, x.Effective.Local().Format(isoDay), x.EffectNote, nil}
		for _, l := range v.Lines {
			x := line{l.Item.Number, l.Action, l.FromRev, l.NewRev, nil, l.What, l.Stock}
			if l.Action == domain.Revise {
				x.Fits = &l.Fits
			}
			row.Items = append(row.Items, x)
		}
		out = append(out, row)
	}
	return c.JSON(http.StatusOK, map[string]any{"changes": out})
}

func (h *handler) apiRequest(c *web.Ctx) error {
	var in struct {
		Item     string `json:"item"`
		Problem  string `json:"problem"`
		Proposal string `json:"proposal"`
	}
	if err := c.ReadJSON(&in); err != nil {
		return err
	}
	in.Problem, in.Proposal = strings.TrimSpace(in.Problem), strings.TrimSpace(in.Proposal)
	if in.Problem == "" || utf8.RuneCountInString(in.Problem) > 500 || utf8.RuneCountInString(in.Proposal) > 500 {
		return fault.Invalid("problem", "Send problem with 1 to 500 characters. proposal is optional and has the same limit.")
	}
	id, err := h.svc.RaiseRequest(c.Actor(), in.Item, in.Problem, in.Proposal)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusCreated, map[string]any{"id": id, "status": domain.RequestOpen})
}
