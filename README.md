# facts-inventory

facts-inventory receives the records of
[hostfacts](https://github.com/zinrai/hostfacts) and other producers over
HTTP, keeps them as received in PostgreSQL, and gives them out and searches
them over HTTP. It has no pages:
[facts-ui](https://github.com/zinrai/facts-ui) shows the hosts to a person,
and whatever hands the records to another system is one more client of the
same API.

It checks every line against the record form of
[facts-record](https://github.com/zinrai/facts-record),
and treats records the same way whatever their kind. What a kind's data
means, and what to do about it, is left to its clients. Why the facts
family is built this way is in
[facts-design](https://github.com/zinrai/facts-design).

## Requirements

- Linux on amd64
- PostgreSQL, with a database facts-inventory may create tables in

## Installation

Download a package or the binary from
[Releases](https://github.com/zinrai/facts-inventory/releases).

## Usage

```bash
$ facts-inventory -listen 127.0.0.1:8080 \
    -database postgres://facts@db.example.com/facts \
    -max-connections 10 -max-scans 4
```

Print the version:
```bash
$ facts-inventory -version
```

- `-listen ADDR` (required): the address to listen on.
- `-database URL` (required): the PostgreSQL database, as a URL or as
  `key=value` pairs. Leave the password out of it, where every user can read
  it in the process list, and put it in `~/.pgpass` of the user
  facts-inventory runs as. `pool_max_conns` is not said in it:
  `-max-connections` says it.
- `-max-connections N` (required): how many connections to the PostgreSQL
  this process takes at most.
- `-max-scans N` (required): how many scans this process serves at once,
  at least 1 and at most `-max-connections` less 2; see [Scans](#scans).

None of them has a default: several facts-inventory share one
PostgreSQL, and what it is sized for is known to whoever runs them.
With R of them running, the PostgreSQL gets up to
`R x -max-connections` connections, which must fit in its
`max_connections`, and serves up to `R x -max-scans` scans at once.

facts-inventory speaks plain HTTP, with no TLS, authentication or
authorization. Listen on a loopback or
private address and put a proxy in front for those, such as nginx or a
Kubernetes Ingress. Whoever can reach `POST /api/records` can write the
records of any `machine_id`, and whoever can reach
`DELETE /api/hosts/MACHINE_ID` can delete any host: let the hosts through
to `POST /api/records` alone, and to the rest those who read and those
who may delete. Let the proxy pass a body of up to 32 MiB: nginx refuses
one over 1 MiB by default (`client_max_body_size`).

facts-inventory stops on SIGINT or SIGTERM, after the requests in flight
finish or after 30 seconds, whichever comes first. A client that stops
reading an answer for 30 seconds is cut off.

## systemd

[systemd/facts-inventory.service](systemd/facts-inventory.service) runs
facts-inventory as a user systemd makes for the run, which has no home and
so no `~/.pgpass`: the password is read from `/etc/facts-inventory/pgpass`
instead, a line of the form of `~/.pgpass` that root alone reads. Put the
unit in `/etc/systemd/system/`, set the flags in its `ExecStart`, write the
password and start it:

```bash
$ sudo install -m 644 facts-inventory.service /etc/systemd/system/
$ sudo install -d -m 700 /etc/facts-inventory
$ echo 'db.example.com:5432:facts:facts:PASSWORD' | sudo install -m 600 /dev/stdin /etc/facts-inventory/pgpass
$ sudo systemctl daemon-reload
$ sudo systemctl enable --now facts-inventory
```

## Receiving

Hosts send their records with whatever HTTP client they have; anything that
makes this request will do.

`POST /api/records`, with a body of JSON Lines: one record a line, each
conforming to the record form of
[facts-record](https://github.com/zinrai/facts-record),
lines separated by a newline. A request holds as
many lines as the client likes; sending the file of one producer per request
keeps one producer's bad line from holding back the others. A body may be up
to 32 MiB. It holds one record of a `kind` of a `producer` for a
`machine_id`: whatever puts the files of several hosts or several days
together sends the newest of each.

- `200`: every line was checked and the request stored, in one transaction.
  A record is stored only when its `generated_at` is after the stored one of
  its `machine_id`, `producer` and `kind`. A resend changes nothing but
  when the record last arrived, and an older record nothing at all. The
  body counts the lines: `stored N, not newer M`. Sending the same lines
  again is safe.
- `422`: a line does not conform, or is a second record of its kind for
  its host, and nothing was stored. The body names the line and what is
  wrong with it. A line is one JSON object in UTF-8, with no name twice
  in an object. A property the record form does not have is nothing
  wrong: the record is stored and given out with it.
- `413`: the body is larger than 32 MiB.
- `500`: storing failed, and nothing was stored; send the lines again.

A request is answered as soon as its records are stored. They are given
out at once, by `/api/records` and `/api/hosts`. The search is made of
them afterwards, a batch of hosts at a time, and is behind what is
stored by as long as that takes: a second or so, and longer while more
hosts send changed records than are made searchable. It tells how far:
see [Search](#search).

Nothing is refused for it: what waits is stored, and is made searchable
in the order it came. Records whose data did not change, which is most
records of most days, wait for nothing.

## Reading

[openapi.yaml](openapi.yaml) describes every request and response, for a
client to be written or generated from; the tests hold every answer to it.
What follows is what to ask for what.

What is added to these requests and responses is added beside what is
there: a path, a parameter and a property keep their meaning. A client
ignores the properties it does not know. A request with a parameter its
operation does not have is refused with `400`, not answered as if it had
not asked.

### Records

`GET /api/records?machine_id=ID` answers the latest records of a host, and
`GET /api/records?producer=P&kind=K` those of one kind of every host, as
JSON Lines, each line as its host sent it, so what it sends is what
[facts-record](https://github.com/zinrai/facts-record)
describes. One of the two is required, and each parameter narrows the
records. The second is the request for what feeds another system: the
packages of every host are `?producer=hostfacts-dpkg&kind=dpkg`.

A response that ends before its last line was cut short by a failure; the
connection is closed without the end of the body.

### Hosts

`GET /api/hosts?host=NAME[&match=prefix]` answers the hosts of that name
as JSON, by name, or with `match=prefix` those whose name starts with it,
a start of at least 3 characters as in the search. Each comes with when
it last sent and its `oldest_record`, the one generated longest ago.

`GET /api/hosts?oldest_before=TIME`, a time as in RFC 3339, answers the
hosts whose `oldest_record` was generated before it, the oldest first:
those that send no more, and those with a producer that no longer
generates its record.

`GET /api/hosts?received_before=TIME` answers the hosts that sent nothing
since, the one that sent longest ago first. `received_since=TIME` leaves
of the hosts asked for those that sent since: with `oldest_before`, the
hosts that still send and have a record that is generated no more. The
two together tell the hosts that are gone from those with a producer
that fails, however many there are of either.

One of `host`, `oldest_before` and `received_before` is required: nothing
answers every host
without being asked for some of them, and neither are the records given
out all at once. The hosts that are answered are answered all, however
many the start of a name or a time takes in, or with `limit=N` the first
N of them: what shows only so many asks for no more than it shows, and
for one more to know that there are more. What needs every host asks for
the kind of record it reads, as `?producer=hostfacts&kind=os`.

`GET /api/hosts/MACHINE_ID` answers when each record of a host was
generated and received, which the records themselves cannot tell. `404`
when no record of the host is kept.

`DELETE /api/hosts/MACHINE_ID` deletes a host that is gone, with its
records at once and its part in every search shortly after, as a record
that changed: `204`, or `404` when no record of it is kept. A host that
still sends is there again with its next records.

### Search

`GET /api/search?q=VALUE[&match=prefix]` is for the question that comes
most often: which hosts have a vulnerable package, a kernel, a BIOS
version, a disk model, a serial. It looks through the string values in the
`data` the hosts sent, of every producer and kind, for those equal to `q`
or, with `match=prefix`, starting with it (`linux-image-` finds every
kernel package). Letters are compared as they are, upper case apart from
lower.

A value is found when it is a string, or a string in a list, that an
object in `data` has as a property, and is at most 1024 bytes. A number, a
truth value and a longer string are in the record and are not searched
for; neither is what is beside `data`, as `host`, which `/api/hosts`
finds.

With `match=prefix`, `q` has at least 3 characters, or the answer is
`400`: fewer start the values of a great many objects. Nothing searches
for what contains `q`: no index answers that, and reading every value
takes longer with every host. What is known by its middle alone is looked
for in the records.

The answer has `rows`, by producer and kind, those most hosts have first.
Each row is an `object` the hosts sent, whole, such as one package at one
version, with how many `hosts` sent the identical one. `truncated` tells
that there were more than 500 rows.

`waiting_since` tells how far behind the search is: when the oldest
change that is stored and not searched yet was stored. The rows and
their counts are of what was stored before it, and exact for that
moment. It is left out when nothing waits. `/api/found` tells it too.

A row's `found` is the URL of its hosts. Follow it as it is; what it is
made of may change. `GET /api/found?...` answers the row again, with its
`hosts` by name, each by its `machine_id` and name: all of them, which is
what hands the hosts to another tool.

facts-inventory does not know what a kind's data means. It finds objects
by their values, so a new producer is searchable as soon as it sends, and
has nothing to say of its data to be so. Whether a version is vulnerable
is not for facts-inventory to judge. Neither is which properties tell one
piece of hardware from another of its make: two servers of one model
differ in their serial and are a row each, so a search for the model
finds the servers, 500 at most, and does not count them. Counting them
is for what knows the kind, as a tool that reads
`/api/records?producer=hostfacts&kind=dmi`.

A host that stops sending keeps its records, and facts-inventory does not
guess why: the host may be out of service, stopped, reinstalled with another
`machine_id`, or what sends its records, or its producer, may fail. It
gives the facts a person decides from: when each record was generated and
when it last arrived. A record that keeps arriving but was generated long
ago points at a producer, one that stopped arriving at the host or what
sends its records. Delete a host that is gone with
`DELETE /api/hosts/MACHINE_ID`, not with SQL: the tables count on each
other.

### Scans

A scan is a request that reads a range of what is kept, or all of it, not
one thing by its key: the records of a kind, the hosts and the search by
the start of a name or value or by a time, and the hosts of a search row
that has more than 500. A request by a `machine_id`, a whole name or a
whole value is none, and neither are the hosts of a row that has fewer:
the row of one host, which a serial leads to, is answered whatever else
is being served.

`-max-scans` of them are served at once. One more is answered `503` at
once, with `Retry-After`, and is to be asked again: nothing is wrong with
it. It is not kept waiting, so that whatever is pressed many times over,
a request for one host, an exact search and the records arriving are
served meanwhile, by the connections the scans leave. One connection is
left for making the records searchable, and one at least for the rest.

The bound is of one process. No process knows of the scans of another.

Every client shares the scans, so a client asks for what it uses and no
more: the records of a kind in one request, not host by host; the hosts
with a `limit` when it shows only some.

## Data

facts-inventory creates its tables on start, if they are missing; see
[schema.sql](schema.sql). It makes nothing else on start: what is derived
from a record is derived after it arrives.

- `hosts`: a row per `machine_id`, with what `GET /api/hosts` answers of the
  host. Its records hang from its row.
- `latest`: the newest record of each host, `producer` and `kind`: what
  every host runs now, not what it ran before. `line` is the record as the
  host sent it.
- `waiting`: the hosts with a change the search does not know yet.
- `objects`, `host_objects`, `object_values` and `indexed`: the search
  index. Every distinct object in the records that has a value to find
  it by, once; how many hosts have it; which host has which; the string
  values a search finds it by; and what the index holds of each record.
  It is made again for a record when its data changes, and only then:
  hosts resend unchanged facts every day. An object no host has any more
  is deleted.

Every request is stored in one transaction: a request that fails stores
nothing, and the host sends it again on its next run. The requests about
one host take turns.

The search index is written for a batch of waiting hosts at a time, in one
transaction: a search sees each of them as it was or as it is, never
between. One facts-inventory at a time does it, of all that run on the
database, and how many hosts a second it makes searchable does not grow
with their number; storing records does. A host that is new, or changed
most of what it has, takes the longest; one that changed a few packages
little; one that changed nothing does not wait at all.

A value with `\u0000` in it is in its record and is not searched for.

## Development

[docker-compose.yml](docker-compose.yml) runs PostgreSQL on
127.0.0.1:5432, whose password, `facts`, is for development only. Start it,
and facts-inventory built from this tree on 127.0.0.1:8080:

```bash
$ docker compose up -d --wait
$ go build
$ PGPASSWORD=facts ./facts-inventory -listen 127.0.0.1:8080 \
    -database postgres://facts@127.0.0.1/facts -max-connections 4 -max-scans 2
```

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
    -seed example -unique serial,uuid,asset_tag,mac_address,permanent_mac_address,wwid \
    -addresses 10.0.0.0/8,2001:db8::/32 -at "$(date -u +%FT%TZ)"; done
$ printf '%s\n' $out/*/*/*.jsonl | xargs -P 8 -I {} curl -sSf -o /dev/null --data-binary @{} http://127.0.0.1:8080/api/records
```

Then ask which hosts are behind in openssl, or look at them with
[facts-ui](https://github.com/zinrai/facts-ui):

```bash
$ curl -s 'http://127.0.0.1:8080/api/search?q=openssl'
```

To try hosts like yours, take the record files of one of them as the
template, as facts-fixture shows.

Stop facts-inventory with Ctrl-C, then PostgreSQL, and drop its data:

```bash
$ docker compose down -v
```

The tests need a PostgreSQL database they may create schemas in, given as
`FACTS_INVENTORY_TEST_DATABASE`, such as the one above:

```bash
$ docker compose up -d --wait
$ FACTS_INVENTORY_TEST_DATABASE=postgres://facts:facts@localhost/facts go test ./...
```

## License

This project is licensed under the [MIT License](./LICENSE).
