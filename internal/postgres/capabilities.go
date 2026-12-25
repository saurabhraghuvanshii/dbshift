package postgres

// AdapterName identifies the self-managed PostgreSQL adapter.
const AdapterName = "postgresql"

// Support says whether an adapter can do something in this build.
type Support string

// Support levels. Only Available may be relied on.
const (
	Available Support = "available"
	Planned   Support = "planned"
)

// Capability is one operation from the adapter contract.
type Capability struct {
	Operation string  `json:"operation"`
	Support   Support `json:"support"`
	Phase     int     `json:"phase"`
}

// Adapter describes one kind of database server.
type Adapter struct {
	Name         string       `json:"name"`
	Title        string       `json:"title"`
	Capabilities []Capability `json:"capabilities"`
}

// Adapters is the capability matrix. Mark an operation Available only once it
// is implemented and tested.
func Adapters() []Adapter {
	return []Adapter{
		{AdapterName, "PostgreSQL (self-managed)", []Capability{
			{"discover", Available, 2},
			{"preflight", Available, 3},
			{"bootstrap", Available, 5},
			{"observe_progress", Available, 5},
			{"verify_barrier", Planned, 11},
			{"fence", Planned, 12},
			{"promote", Planned, 12},
			{"reconcile", Planned, 12},
			{"reverse_sync", Planned, 13},
		}},
		{"aws-rds", "AWS RDS and Aurora PostgreSQL", []Capability{
			{"discover", Planned, 17},
			{"preflight", Planned, 17},
			{"bootstrap", Planned, 17},
			{"observe_progress", Planned, 17},
			{"verify_barrier", Planned, 17},
			{"fence", Planned, 17},
			{"promote", Planned, 17},
			{"reconcile", Planned, 17},
			{"reverse_sync", Planned, 17},
		}},
	}
}
