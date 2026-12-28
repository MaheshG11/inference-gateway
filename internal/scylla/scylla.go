// Package scylla connects to a ScyllaDB cluster.
package scylla

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/gocql/gocql"
)

const (
	connectTimeout = 10 * time.Second
	queryTimeout   = 10 * time.Second // for one attempt on one node
)

// Connect returns a session on a keyspace, which must exist. hosts are the addresses
// of some nodes; the others are found through them, so one that is up is enough.
// Create one session, share it, and close it at the end.
//
// Every read and write waits for most of the copies in this datacenter, so a read
// sees every write that was finished before it.
func Connect(hosts []string, keyspace string) (*gocql.Session, error) {
	if !validName.MatchString(keyspace) {
		return nil, fmt.Errorf("scylla: %q is not a valid keyspace name", keyspace)
	}
	return open(hosts, keyspace)
}

// CreateKeyspace creates a keyspace that keeps copies of every row on different
// nodes, unless it exists; it does not change an existing one.
func CreateKeyspace(ctx context.Context, hosts []string, name string, copies int) error {
	if !validName.MatchString(name) || copies < 1 {
		return fmt.Errorf("scylla: cannot create keyspace %q with %d copies", name, copies)
	}
	db, err := open(hosts, "")
	if err != nil {
		return err
	}
	defer db.Close()
	// Names cannot be passed as values, so they are checked above.
	err = db.Query(fmt.Sprintf(`CREATE KEYSPACE IF NOT EXISTS %s WITH replication =
		{'class': 'NetworkTopologyStrategy', 'replication_factor': %d}`, name, copies)).WithContext(ctx).Exec()
	if err != nil {
		return fmt.Errorf("scylla: create keyspace: %w", err)
	}
	return nil
}

var validName = regexp.MustCompile(`^[a-z][a-z0-9_]{0,47}$`)

func open(hosts []string, keyspace string) (*gocql.Session, error) {
	if len(hosts) == 0 {
		return nil, errors.New("scylla: at least one host is required")
	}
	c := gocql.NewCluster(hosts...)
	c.Keyspace = keyspace
	c.ConnectTimeout = connectTimeout
	c.Timeout = queryTimeout
	c.Consistency = gocql.LocalQuorum
	c.SerialConsistency = gocql.LocalSerial // the same for IF NOT EXISTS
	// Ask a node that has the row, so that it need not be fetched from another one.
	c.PoolConfig.HostSelectionPolicy = gocql.TokenAwareHostPolicy(gocql.RoundRobinHostPolicy())
	db, err := c.CreateSession()
	if err != nil {
		return nil, fmt.Errorf("scylla: %w", err)
	}
	return db, nil
}
