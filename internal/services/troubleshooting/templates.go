package troubleshooting

// Check, remedy and collection templates are provider-internal: the public API
// references them by id and exposes the collections they produce, but not their
// definitions. The emulator seeds a small catalog so the endpoints return
// something coherent and the statuses can be derived from emulated state.

const (
	templateCreated  = "2026-01-06T09:00:00.000Z"
	templateModified = "2026-04-02T11:30:00.000Z"
)

type checkTemplate struct {
	id          int64
	name        string
	description string
	objectType  string
	remedyIDs   []int64
}

type remedyTemplate struct {
	id          int64
	name        string
	label       string
	description string
	checkIDs    []int64
}

type templateNode struct {
	checkTemplateID int64
	runConcurrent   bool
	ignoreErrors    bool
	children        []templateNode
}

type collectionTemplate struct {
	id          int64
	name        string
	description string
	checks      []templateNode
}

var checkTemplates = []checkTemplate{
	{id: 1, name: "Instance state", description: "Checks whether the compute instance is running.", objectType: "vserver", remedyIDs: []int64{1}},
	{id: 2, name: "Instance snapshots", description: "Checks whether the compute instance has at least one snapshot.", objectType: "vserver"},
	{id: 3, name: "Firewall protection", description: "Checks whether the compute instance is assigned to a firewall.", objectType: "vserver"},
}

var remedyTemplates = []remedyTemplate{
	{id: 1, name: "instance_restart_remedy_name", label: "Instance restart", description: "instance_restart_remedy_description", checkIDs: []int64{1}},
	{id: 2, name: "success_remedy_name", label: "Success remedy", description: "success_remedy_description"},
	{id: 3, name: "instance_firewall_detach_remedy_name", label: "Firewall detach", description: "instance_firewall_detach_remedy_description"},
}

var collectionTemplates = []collectionTemplate{
	{
		id: 1, name: "Instance checks",
		description: "State, snapshot and firewall checks for a compute instance",
		checks: []templateNode{
			{checkTemplateID: 1, runConcurrent: true},
			{checkTemplateID: 2, runConcurrent: true},
			{checkTemplateID: 3, runConcurrent: true},
		},
	},
	{
		id: 2, name: "Instance quick check",
		description: "Instance state only",
		checks:      []templateNode{{checkTemplateID: 1, runConcurrent: true}},
	},
}

func checkTemplateByID(id int64) (checkTemplate, bool) {
	for _, t := range checkTemplates {
		if t.id == id {
			return t, true
		}
	}
	return checkTemplate{}, false
}

func remedyTemplateByID(id int64) (remedyTemplate, bool) {
	for _, t := range remedyTemplates {
		if t.id == id {
			return t, true
		}
	}
	return remedyTemplate{}, false
}

func collectionTemplateByID(id int64) (collectionTemplate, bool) {
	for _, t := range collectionTemplates {
		if t.id == id {
			return t, true
		}
	}
	return collectionTemplate{}, false
}
