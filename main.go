// Command engineering-change-order-system controls changes to drawings, parts
// and parts lists from the request to the last exchanged print.
package main

import (
	"log"

	"zenvosoft.com/engineering-change-order-system/internal/domain"
	"zenvosoft.com/engineering-change-order-system/internal/handlers"
	"zenvosoft.com/engineering-change-order-system/internal/platform/auth"
	"zenvosoft.com/engineering-change-order-system/internal/platform/web"
	"zenvosoft.com/engineering-change-order-system/ui"
)

func main() {
	app, err := web.New(web.Config{
		Name:    "Engineering Change Order System",
		Tagline: "Control drawing and part changes before release",
		Accent:  "#9a3412",
		Port:    8015,
		RoleNames: map[string]string{
			auth.Viewer:     "Viewer",
			auth.Operator:   "Reviewer",
			auth.Supervisor: "Change engineer",
		},
		Nav: []web.NavItem{
			{Label: "Overview", Path: "/dashboard", Role: auth.Viewer},
			{Label: "Change orders", Path: "/changes", Role: auth.Viewer},
			{Label: "Requests", Path: "/requests", Role: auth.Viewer},
			{Label: "Parts and drawings", Path: "/items", Role: auth.Viewer},
			{Label: "Tasks", Path: "/tasks", Role: auth.Viewer},
			{Label: "Reports", Path: "/reports", Role: auth.Viewer},
			{Label: "Departments", Path: "/departments", Role: auth.Admin},
			{Label: "Change rules", Path: "/settings", Role: auth.Admin},
		},
		Templates: ui.Templates,
		Static:    ui.Static,
	})
	if err != nil {
		log.Fatal(err)
	}
	svc := domain.New(app.DB, app.Audit)
	handlers.Register(app, svc)
	if err := app.Run(); err != nil {
		log.Fatal(err)
	}
}
