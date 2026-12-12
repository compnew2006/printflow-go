// Package templates embeds the HTML templates served by the handlers.
// Templates live here (not in a handler package) so they can be embedded
// with go:embed, which cannot reference parent directories.
package templates

import _ "embed"

//go:embed login.html
var LoginHTML string

//go:embed admin_tenants.html
var AdminTenantsHTML string

//go:embed change_password.html
var ChangePasswordHTML string

//go:embed workshop.html
var WorkshopHTML string

//go:embed management.html
var ManagementHTML string

//go:embed workorder.html
var WorkOrderHTML string

//go:embed invoice.html
var InvoiceHTML string
