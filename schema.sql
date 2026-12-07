-- Applied on every start: it only creates what is missing. One statement
-- at a time, each ending in a semicolon at the end of a line.

-- A host, by the machine_id it sends, with what the hosts are asked for:
-- kept as its records arrive, not summarized from them when asked. Its
-- number, not its machine_id, is what its records and the search index
-- hold: a number is 8 bytes where the machine_id is 32, tens of millions
-- of times. Its records go when its row goes; the search is told by a
-- row in waiting. host is in C, so that a prefix is a range of
-- hosts_host.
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
CREATE INDEX IF NOT EXISTS hosts_received ON hosts (last_received_at, host, machine_id);

-- The newest record of each producer and kind of a host: the inventory.
-- line is the record as the host sent it. data_hash is of its data as
-- sent: it tells a record whose data did not change, which is every
-- record of most days, without reading it. The data itself is in line and
-- nowhere else.
CREATE TABLE IF NOT EXISTS latest (
    host_id      bigint      NOT NULL REFERENCES hosts ON DELETE CASCADE,
    producer     text        NOT NULL,
    kind         text        NOT NULL,
    host         text        NOT NULL,
    generated_at timestamptz NOT NULL,
    received_at  timestamptz NOT NULL,
    line         text        NOT NULL,
    data_hash    bytea       NOT NULL,
    PRIMARY KEY (host_id, producer, kind)
);

-- The hosts with a record stored, or deleted, that the search does not
-- know yet: a queue. No key by host, so that a request never waits for
-- the batch that reads its host's row: it adds another. since is when
-- the request that added the row began.
--
-- No foreign key, here or on the tables below: a host that was deleted
-- waits here to be taken out of the search, and the tables below are
-- written by one path, a batch at a time, where a check of every row
-- against its parent doubled the time of writing the links.
CREATE TABLE IF NOT EXISTS waiting (
    seq     bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    host_id bigint      NOT NULL,
    since   timestamptz NOT NULL
);

-- What the search holds of each record: the data_hash it was made from,
-- and its objects. A record waits while its data_hash is another. The
-- objects are a list here, not rows found through host_objects: what a
-- newer record gives its host and takes from it is the difference of two
-- lists, and host_objects needs no index by host for it.
CREATE TABLE IF NOT EXISTS indexed (
    host_id  bigint   NOT NULL,
    producer text     NOT NULL,
    kind     text     NOT NULL,
    hash     bytea    NOT NULL,
    objects  bigint[] NOT NULL,
    PRIMARY KEY (host_id, producer, kind)
);

-- Every distinct object in the data of the records that has a value of
-- its own (a package, a disk, a BIOS), once, however many hosts have it:
-- what a search looks through. Whole, as the hosts sent it: two servers
-- of one model, which differ in their serial, are two objects. Telling
-- them for one needs to know what a serial is, which is for a consumer
-- that knows the kind. key tells an object from every other: a hash of
-- its producer, kind and members, see objectKey. Not the object itself:
-- a B-tree entry cannot hold a large one. written is the object in the
-- producer's key order, for display. hosts counts the hosts that have
-- it, kept as records are made searchable: a search would count millions
-- of links each time. An object no host has any more is deleted.
CREATE TABLE IF NOT EXISTS objects (
    id       bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    key      bytea   NOT NULL UNIQUE,
    producer text    NOT NULL,
    kind     text    NOT NULL,
    written  text    NOT NULL,
    hosts    integer NOT NULL
);

-- Which host has which object, by object: the hosts of a search row are
-- read from the key's index, side by side, without the table. By host
-- they are in indexed.
CREATE TABLE IF NOT EXISTS host_objects (
    object_id bigint NOT NULL,
    host_id   bigint NOT NULL,
    PRIMARY KEY (object_id, host_id)
);

-- Every string value of an object, a list's items included, to find
-- objects by value through a B-tree rather than by reading each object.
-- Not the values over 1024 bytes: a B-tree entry does not hold them.
-- COLLATE "C": a prefix is then a range of the index.
--
-- shared tells that more than one host has had the object at once. A
-- search answers the objects with the most hosts first, and a value may
-- be in a million objects one host each has, as the maker of every disk
-- is: by an index of each, the shared ones are read, few as they are, and
-- of the others only as many as are answered. It is not taken back when
-- the hosts of an object fall to one: such an object is read among the
-- shared, where its count puts it last, and nothing is wrong.
CREATE TABLE IF NOT EXISTS object_values (
    value     text COLLATE "C" NOT NULL,
    object_id bigint  NOT NULL,
    shared    boolean NOT NULL,
    PRIMARY KEY (object_id, value)
);

CREATE INDEX IF NOT EXISTS object_values_shared ON object_values (value, object_id) WHERE shared;
CREATE INDEX IF NOT EXISTS object_values_single ON object_values (value, object_id) WHERE NOT shared;
