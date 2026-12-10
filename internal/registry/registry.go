// Package registry lists every emulated API area in one place, so the binary
// and the coverage tests always enable the same set of services.
package registry

import (
	"github.com/stefansaftic/contalocal/internal/admin"
	"github.com/stefansaftic/contalocal/internal/audit"
	"github.com/stefansaftic/contalocal/internal/runtime"
	"github.com/stefansaftic/contalocal/internal/server"
	"github.com/stefansaftic/contalocal/internal/services/datacenters"
	"github.com/stefansaftic/contalocal/internal/services/dns"
	"github.com/stefansaftic/contalocal/internal/services/domains"
	"github.com/stefansaftic/contalocal/internal/services/firewalls"
	"github.com/stefansaftic/contalocal/internal/services/iam"
	"github.com/stefansaftic/contalocal/internal/services/images"
	"github.com/stefansaftic/contalocal/internal/services/instances"
	"github.com/stefansaftic/contalocal/internal/services/networks"
	"github.com/stefansaftic/contalocal/internal/services/objectstorage"
	"github.com/stefansaftic/contalocal/internal/services/secrets"
	"github.com/stefansaftic/contalocal/internal/services/tags"
	"github.com/stefansaftic/contalocal/internal/services/troubleshooting"
	"github.com/stefansaftic/contalocal/internal/services/vips"
)

// Services returns every service for the given instance runtime.
func Services(drv runtime.Driver) []server.Service {
	inst := instances.New(drv)
	return []server.Service{
		tags.New(), secrets.New(), images.New(), inst,
		instances.NewSnapshots(inst), networks.New(drv), vips.New(), firewalls.New(drv), admin.New(),
		iam.NewUsers(), iam.NewRoles(), iam.NewAccounts(), audit.New(), datacenters.New(), dns.New(),
		objectstorage.New(), domains.New(), troubleshooting.New(),
	}
}
