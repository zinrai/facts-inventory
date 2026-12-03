# facts-inventory

facts-inventory receives the records of
[hostfacts](https://github.com/zinrai/hostfacts) and other producers over
HTTP, keeps them as received in PostgreSQL, and shows the hosts on a few
pages. One binary serves the HTTP API and the pages.

It checks every line against hostfacts'
[record.schema.json](https://github.com/zinrai/hostfacts/blob/main/record.schema.json),
and shows records the same way whatever their kind. What a kind's data
means, and what to do about it, is left to whoever reads them.

## Requirements

- Linux on amd64
- PostgreSQL, with a database facts-inventory may create tables in

## Installation

Download a package or the binary from
[Releases](https://github.com/zinrai/facts-inventory/releases).

## Usage

```bash
$ facts-inventory -listen 127.0.0.1:8080 -database postgres://facts@db.example.com/facts
```

Print the version:
```bash
$ facts-inventory -version
```

- `-listen ADDR` (required): the address to listen on.
- `-database URL` (required): the PostgreSQL database, as a URL or as
  `key=value` pairs. Leave the password out of it, where every user can read
  it in the process list, and put it in `~/.pgpass` of the user
  facts-inventory runs as.

facts-inventory speaks plain HTTP, with no TLS, authentication or
authorization, for the pages and the API alike. Listen on a loopback or
private address and put a proxy in front for those, such as nginx or a
Kubernetes Ingress. Whoever can reach `POST /api/records` can write the
records of any `machine_id`, so let through only the hosts. Let the proxy
pass a body of up to 32 MiB: nginx refuses one over 1 MiB by default
(`client_max_body_size`).

facts-inventory stops on SIGINT or SIGTERM after the requests in flight
finish.

## Receiving

Hosts send their records with whatever HTTP client they have; anything that
makes this request will do.

`POST /api/records`, with a body of JSON Lines: one record a line, each
conforming to
[record.schema.json](https://github.com/zinrai/hostfacts/blob/main/record.schema.json),
lines separated by a newline. A request holds as many lines as the client
likes; sending the file of one producer per request keeps one producer's
bad line from holding back the others. A body may be up to 32 MiB.

- `200`: every line was checked and the request stored, in one transaction.
  A record is stored only when its `generated_at` is after the stored one of
  its `machine_id`, `producer` and `kind`; a resend, or an older record,
  changes nothing but when the record last arrived. The body counts the
  lines: `stored N, not newer M`. Sending the same lines again is safe.
- `422`: a line does not conform, and nothing was stored. The body names the
  line and what is wrong with it.
- `413`: the body is larger than 32 MiB.
- `500`: storing failed, and nothing was stored; send the lines again.

## Finding hosts

The first page is a search, for the question that comes most often: which
hosts have a vulnerable package, a kernel, a BIOS version, a disk model, a
serial. It looks through every string value the hosts sent, of every
producer and kind, either equal to what is typed or starting with it
(`linux-image-` finds every kernel package).

The result is a table per producer and kind. Each row is an object the
hosts sent, such as one package at one version, with how many hosts have
it; identical objects are counted once. The cell that matched is marked
and comes first. A row leads to the hosts that have the object, with when
each record was generated and received, and their names as text for
`ansible --limit @FILE`, or as CSV.

facts-inventory does not know what a kind's data means. It finds objects
by their values and shows them from the shape of the JSON, so a new
producer is searchable as soon as it sends. Whether a version is
vulnerable is not for it to judge.

- `/?q=VALUE[&match=prefix]`: the search.
- `/found?producer=P&kind=K&object=JSON&q=VALUE[&per_host=KEYS][&match=prefix]`:
  the hosts of a search row, as the search links to it; `&format=txt` and
  `&format=csv` for other tools.
- `/hosts`: every host, sortable by when it last sent.
- `/hosts/MACHINE_ID`: the latest records of a host.
- `GET /api/search?q=VALUE[&match=prefix]`: the search as JSON.
- `GET /api/found?...`: the hosts of a search row as JSON, with the
  parameters of `/found`.
- `GET /api/hosts`: the hosts as JSON: `machine_id`, `host`,
  `last_generated_at`, `last_received_at`, `records`.
- `GET /api/hosts/MACHINE_ID`: the latest records of a host as JSON Lines,
  as received.

A host that stops sending keeps its records, and facts-inventory does not
guess why: the host may be out of service, stopped, reinstalled with another
`machine_id`, or what sends its records, or its producer, may fail. It
gives the facts a person decides from: when each record was generated and
when it last arrived. A record that keeps arriving but was generated long
ago points at a producer, one that stopped arriving at the host or what
sends its records. Delete the records of a host that is gone with
`DELETE FROM latest WHERE machine_id = '...'`; it drops out of every search.

## Data

facts-inventory creates its tables on start, if they are missing; see
[schema.sql](schema.sql).

- `latest`: the newest record of each `machine_id`, `producer` and `kind`:
  what every host runs now, not what it ran before. `line` is the record as
  the host sent it; `data` is its `data` as `jsonb`, and can be rebuilt from
  `line`.
- `objects`, `host_objects` and `object_values`: the search index. Every
  distinct object in `data` that has a value of its own, once, which hosts
  have it, and its string values. They are rebuilt for a record when its
  data changes, and derived from `latest` alone.

Every request is stored in one transaction: a request that fails stores
nothing, and the host sends it again on its next run.

`jsonb` cannot hold `\u0000`; a record with it in `data` is not stored, and
the request fails with 500.

## Development

[docker-compose.yml](docker-compose.yml) runs facts-inventory, built from
this tree, on 127.0.0.1:8080, with PostgreSQL on 127.0.0.1:5432 whose
password, `facts`, is for development only:

```bash
$ docker compose up -d --build --wait
```

The image is for development; releases ship the binary and packages only.

[examples/](examples) holds five groups of fictional hosts, 5000 in all,
each as the record files of one host and the names of the hosts like it:
Debian 12 on PowerEdge servers, Debian 13 on ProLiant servers and Debian
13 virtual machines with Docker, and, under `-old`, hosts of the first and
the last whose openssl, kernel and BIOS are behind. Every host has an
address of its own in 10.0.0.0/8, a /16 per group, as the documentation
addresses of IPv4 are too few for them; these may be addresses of real
hosts on your network, so run nothing against the fake ones. Write the
hosts of each group with
[facts-fixture](https://github.com/zinrai/facts-fixture), and send each
host's files:

```bash
$ out=$(mktemp -d)
$ for g in examples/*/; do facts-fixture -template $g -out $out/$(basename $g) -names $g/names.txt \
    -seed example -unique serial,uuid,mac_address,permanent_mac_address,wwid \
    -addresses 10.0.0.0/8,2001:db8::/32 -at "$(date -u +%FT%TZ)"; done
$ printf '%s\n' $out/*/*/*.jsonl | xargs -P 8 -I {} curl -sSf -o /dev/null --data-binary @{} http://127.0.0.1:8080/api/records
```

Then search for `openssl` to see which hosts are behind, or for
`web-tokyo-` as the start of a host name. To try hosts like yours, take
the record files of one of them as the template, as facts-fixture shows.

Stop it and drop its data:

```bash
$ docker compose down -v
```

The tests need a PostgreSQL database they may create schemas in, given as
`FACTS_INVENTORY_TEST_DATABASE`, such as the one above:

```bash
$ docker compose up -d --wait postgres
$ FACTS_INVENTORY_TEST_DATABASE=postgres://facts:facts@localhost/facts go test ./...
```

## License

This project is licensed under the [MIT License](./LICENSE).
