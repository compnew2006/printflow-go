// Package tenant provisions tenants: registry row, tenant database file
// and seeded tenant admin.
package tenant

// Tenant is a row of the system registry's tenants table.
type Tenant struct {
	ID               int64
	Slug, Name, Plan string
	Status           string
}
