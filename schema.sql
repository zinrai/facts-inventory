-- Applied on every start: it only creates what is missing. One statement
-- at a time, each ending in a semicolon at the end of a line.

-- A host, by the machine_id it sends, with what the hosts are asked for:
-- kept as its records arrive, not summarized from them when asked. Its
-- number, not its machine_id, is what its records and the search index
-- hold: a number is 8 bytes where the machine_id is 32, tens of millions
-- of times. Everything kept of a host goes when its row goes. host is in
-- C, so that a prefix is a range of hosts_host.
CREATE TABLE IF NOT EXISTS hosts (
    id                  bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    machine_id          text        NOT NULL UNIQUE,
    host                text COLLATE "C" NOT NULL,
    last_generated_at   timestamptz NOT NULL,
    last_received_at    timestamptz NOT NULL,
    records             integer     NOT NULL,
    oldest_producer     text        NOT NULL,
    oldest_kind         text        NOT NULL,
    oldest_generated_at timestamptz NOT NULL,
    oldest_received_at  timestamptz NOT NULL
);

-- The orders the hosts are asked in.
CREATE INDEX IF NOT EXISTS hosts_host ON hosts (host, machine_id);
CREATE INDEX IF NOT EXISTS hosts_oldest ON hosts (oldest_generated_at, host, machine_id);

-- The newest record of each producer and kind of a host: the inventory.
-- line is the record as the host sent it. index_md5 is of what the search
-- index is made from, the data and the names in per_host: it tells a
-- record that changed neither, which is every record of most days. The
-- data itself is in line and nowhere else.
CREATE TABLE IF NOT EXISTS latest (
    host_id      bigint      NOT NULL REFERENCES hosts ON DELETE CASCADE,
    producer     text        NOT NULL,
    kind         text        NOT NULL,
    host         text        NOT NULL,
    generated_at timestamptz NOT NULL,
    received_at  timestamptz NOT NULL,
    line         text        NOT NULL,
    index_md5    text        NOT NULL,
    PRIMARY KEY (host_id, producer, kind)
);

-- Every distinct object in the data of latest that has a value of its own
-- (a package, a disk, a BIOS), once, however many hosts have it: what a
-- search looks through. obj is without the properties its record names in
-- per_host, at any depth, so that the servers of one model are one object,
-- not one each; per_host are those the object had, and part of what it
-- is. written keeps the producer's key order for display. hosts counts the
-- hosts that have it, kept as records arrive: a search would count
-- millions of links each time. An object no host has any more stays, with
-- a count of 0, and is not deleted: a request that is about to give it a
-- host again would fail, and such objects, the versions a fleet moved on
-- from, are few against the links.
CREATE TABLE IF NOT EXISTS objects (
    id       bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    producer text    NOT NULL,
    kind     text    NOT NULL,
    obj      jsonb   NOT NULL,
    written  text    NOT NULL,
    per_host text[]  NOT NULL,
    hosts    integer NOT NULL DEFAULT 0
);

-- A hash, not obj itself: a B-tree entry cannot hold a large object.
CREATE UNIQUE INDEX IF NOT EXISTS objects_key ON objects (producer, kind, md5(obj::text), per_host);

-- Which host has which object. host_objects_object answers the hosts of
-- an object without reading the table: its rows lie host by host, and
-- those of one object are one page each. What a host has of its own of an
-- object is not here but in own_values, a row a value: a host with a
-- hundred disks of one model has two hundred, which one row of an index
-- would not hold.
CREATE TABLE IF NOT EXISTS host_objects (
    host_id   bigint NOT NULL REFERENCES hosts ON DELETE CASCADE,
    object_id bigint NOT NULL REFERENCES objects,
    PRIMARY KEY (host_id, object_id)
);

CREATE INDEX IF NOT EXISTS host_objects_object ON host_objects (object_id, host_id);

-- Every string value of an object, a list's items included, to find
-- objects by value through a B-tree rather than by reading each object.
-- Not the values over 1024 bytes: a B-tree entry does not hold them.
-- COLLATE "C": a prefix is then a range of the index.
CREATE TABLE IF NOT EXISTS object_values (
    value     text COLLATE "C" NOT NULL,
    object_id bigint NOT NULL REFERENCES objects,
    PRIMARY KEY (object_id, value)
);

CREATE INDEX IF NOT EXISTS object_values_value ON object_values (value, object_id);

-- Every string value a host has of its own, to find a host by its serial
-- and the hosts of a network by the start of their addresses.
CREATE TABLE IF NOT EXISTS own_values (
    value     text COLLATE "C" NOT NULL,
    object_id bigint NOT NULL,
    host_id   bigint NOT NULL,
    PRIMARY KEY (host_id, object_id, value),
    FOREIGN KEY (host_id, object_id) REFERENCES host_objects ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS own_values_value ON own_values (value, object_id, host_id);
