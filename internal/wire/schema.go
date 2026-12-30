package wire

//go:generate go run ./gen

// schema describes one named numeric wire type.
type schema struct {
	Kind     string
	Impl     string
	Variants map[uint64]member
	Fields   map[uint64]member
	Reserved map[uint64]bool
}

// member describes a numbered variant or field in a schema.
type member struct {
	Name     string
	Type     string
	Kind     string
	Fields   map[uint64]member
	Optional bool
}

var tables = map[string]schema{}
