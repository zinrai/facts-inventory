package main

import (
	"context"

	"github.com/jackc/pgx/v5"
)

type link struct {
	object, host int64
}

// plan is what a batch changes in the search: the links that came and
// went, and by how much the count of hosts of each object moves.
type plan struct {
	came, went []link
	moved      map[int64]int32
}

// planLinks works out what the records give their hosts and take from
// them: the difference between the objects of each and those the search
// holds of it. A record that is gone takes all of them.
func planLinks(changed []changedRecord, had map[recordOf]indexedRecord, ids map[objectKey]int64) plan {
	p := plan{moved: map[int64]int32{}}
	for _, c := range changed {
		is, was := idsOf(c, ids), had[c.of].objects
		p.add(c.of.host, notIn(is, was))
		p.take(c.of.host, notIn(was, is))
	}
	for _, r := range had {
		if r.gone {
			p.take(r.of.host, r.objects)
		}
	}
	return p
}

func (p *plan) add(host int64, objects []int64) {
	for _, o := range objects {
		p.came = append(p.came, link{o, host})
		p.moved[o]++
	}
}

func (p *plan) take(host int64, objects []int64) {
	for _, o := range objects {
		p.went = append(p.went, link{o, host})
		p.moved[o]--
	}
}

func notIn(ids, others []int64) []int64 {
	among := make(map[int64]bool, len(others))
	for _, id := range others {
		among[id] = true
	}
	var missing []int64
	for _, id := range ids {
		if !among[id] {
			missing = append(missing, id)
		}
	}
	return missing
}

func columns(links []link) ([]int64, []int64) {
	objects, hosts := make([]int64, 0, len(links)), make([]int64, 0, len(links))
	for _, l := range links {
		objects, hosts = append(objects, l.object), append(hosts, l.host)
	}
	return objects, hosts
}

func (p plan) write(ctx context.Context, tx pgx.Tx) error {
	objects, hosts := columns(p.went)
	if _, err := tx.Exec(ctx, `
DELETE FROM host_objects l USING unnest($1::bigint[], $2::bigint[]) AS t(o, h)
WHERE l.object_id = t.o AND l.host_id = t.h`, objects, hosts); err != nil {
		return err
	}
	objects, hosts = columns(p.came)
	if _, err := tx.Exec(ctx, `
INSERT INTO host_objects (object_id, host_id) SELECT * FROM unnest($1::bigint[], $2::bigint[])`, objects, hosts); err != nil {
		return err
	}
	unused, err := countHosts(ctx, tx, p.moved)
	if err != nil {
		return err
	}
	return deleteObjects(ctx, tx, unused)
}

// countHosts moves the count of hosts of the objects, and marks the
// values of those a second host came to have. It returns the objects no
// host has any more.
func countHosts(ctx context.Context, tx pgx.Tx, moved map[int64]int32) ([]int64, error) {
	var ids []int64
	var by []int32
	for id, n := range moved {
		ids, by = append(ids, id), append(by, n)
	}
	rows, err := tx.Query(ctx, `
UPDATE objects o SET hosts = o.hosts + d.n
FROM unnest($1::bigint[], $2::integer[]) AS d(id, n)
WHERE o.id = d.id
RETURNING o.id, o.hosts - d.n, o.hosts`, ids, by)
	if err != nil {
		return nil, err
	}
	var unused, shared []int64
	var id int64
	var before, after int
	_, err = pgx.ForEachRow(rows, []any{&id, &before, &after}, func() error {
		switch {
		case after == 0:
			unused = append(unused, id)
		case before <= 1 && after > 1:
			shared = append(shared, id)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	_, err = tx.Exec(ctx, `UPDATE object_values SET shared = true WHERE object_id = ANY($1) AND NOT shared`, shared)
	return unused, err
}
