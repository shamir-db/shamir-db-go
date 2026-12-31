// Package vectors compares the cases of the builders with the `request` rows of
// named_vectors.json: the bytes that the TypeScript client gives for a request of that name.
package vectors

import (
	"bytes"
	"cmp"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/shamir-db/shamir-db-go/internal/named"
	"github.com/shamir-db/shamir-db-go/value"
)

// Mark begins the name of a case that has no row.
const Mark = "go: "

// tag stands in the rows where a case has the word `confirm`.
var tag = strings.Repeat("c0", 32)

// Request is a row: the bytes of a request, and the dictionaries that they were made with.
type Request struct {
	Name string
	Body []byte
	// OfQuery: package query builds it, else ddl, admin or migration, or the client itself.
	OfQuery bool
	names   named.Names
}

// byQuery are the operations of package query, and rootsOfQuery its requests that are no batch.
var (
	byQuery      = strings.Fields("from insert_into update set delete_from call batch for_each subscribe unsubscribe")
	rootsOfQuery = strings.Fields("get_record create_cursor fetch_next cancel_cursor")
)

// Read gives the rows of the file at path.
func Read(path string) ([]Request, error) {
	content, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return parse(content)
}

func parse(content []byte) ([]Request, error) {
	var file struct {
		Dictionaries map[string]map[string]struct {
			Incarnation string
			Fields      map[string]string
		}
		Vectors []struct {
			Name, Kind, Hex, Dictionary string
			Named                       json.RawMessage
		}
	}
	if err := json.Unmarshal(content, &file); err != nil {
		return nil, err
	}
	dictionaries := map[string]named.Names{}
	for name, repos := range file.Dictionaries {
		dictionaries[name] = named.Names{}
		for repo, entry := range repos {
			incarnation, err := hex.DecodeString(entry.Incarnation)
			if err != nil || len(incarnation) != 16 {
				return nil, fmt.Errorf("%q is no incarnation", entry.Incarnation)
			}
			ids := map[string]uint64{}
			for id, field := range entry.Fields {
				if ids[field], err = strconv.ParseUint(id, 10, 64); err != nil {
					return nil, err
				}
			}
			dictionaries[name][repo] = named.Dictionary{Incarnation: [16]byte(incarnation), IDs: ids}
		}
	}
	var rows []Request
	for _, row := range file.Vectors {
		if row.Kind != "request" {
			continue
		}
		request, err := named.Parse(row.Named)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", row.Name, err)
		}
		body, err := hex.DecodeString(row.Hex)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", row.Name, err)
		}
		names, known := dictionaries[cmp.Or(row.Dictionary, "full")]
		if !known {
			return nil, fmt.Errorf("%s: there is no dictionary %q", row.Name, row.Dictionary)
		}
		rows = append(rows, Request{Name: row.Name, Body: body, OfQuery: isOfQuery(request), names: names})
	}
	return rows, nil
}

func isOfQuery(request *named.Request) bool {
	if request.Op() != "execute" {
		return slices.Contains(rootsOfQuery, request.Op())
	}
	return !slices.ContainsFunc(request.Operations(), func(op named.Operation) bool { return !slices.Contains(byQuery, op.Name) })
}

// Compare says where cases and rows differ. A case has the name of its row, or begins with Mark.
// notBuilt are the rows that the builders do not make, with the reason. coming are rows of a later
// contract that may be missing. For now they are "read select an aggregate of the value null" and
// "add_schema_rule with the default null"; remove each name when its row arrives.
func Compare(rows []Request, cases map[string]*named.Request, notBuilt map[string]string, coming ...string) (wrong []string) {
	seen := map[string]bool{}
	for _, row := range rows {
		seen[row.Name] = true
		request, built := cases[row.Name]
		_, excused := notBuilt[row.Name]
		switch {
		case built == excused && built:
			wrong = append(wrong, fmt.Sprintf("%q has a case and an excuse", row.Name))
		case built == excused:
			wrong = append(wrong, fmt.Sprintf("%q is not built, and nobody says why", row.Name))
		case built:
			if body, err := row.encode(request); err != nil || !bytes.Equal(body, row.Body) {
				wrong = append(wrong, fmt.Sprintf("%q gives %x, %v, and the row has %x", row.Name, body, err, row.Body))
			}
		}
	}
	for name := range cases {
		if !seen[name] && !strings.HasPrefix(name, Mark) && !slices.Contains(coming, name) {
			wrong = append(wrong, fmt.Sprintf("%q has no row: the name of such a case begins with %q", name, Mark))
		}
	}
	for name := range notBuilt {
		if !seen[name] {
			wrong = append(wrong, fmt.Sprintf("%q is excused and has no row", name))
		}
	}
	slices.Sort(wrong)
	return wrong
}

func (r Request) encode(request *named.Request) ([]byte, error) {
	confirmed, err := request.Confirm(func(string, value.Object) (string, error) { return tag, nil })
	if err != nil {
		return nil, err
	}
	encoded, err := confirmed.Encode(r.names)
	return encoded.Body, err
}
