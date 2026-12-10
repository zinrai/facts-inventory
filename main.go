package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

const usage = "usage: facts-inventory -listen ADDR -database URL -max-connections N -max-scans N | facts-inventory -version"

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	listen := flag.String("listen", "", "listen on `ADDR`, such as 127.0.0.1:8080")
	database := flag.String("database", "", "keep the records in the PostgreSQL database at `URL`, without its password")
	maxConnections := flag.Int("max-connections", 0, "take at most `N` connections to the PostgreSQL")
	maxScans := flag.Int("max-scans", 0, "serve at most `N` scans at once, at most -max-connections less 2")
	showVersion := flag.Bool("version", false, "print the version and exit")
	flag.Parse()
	if flag.NArg() > 0 {
		return fmt.Errorf("unexpected arguments %q; %s", flag.Args(), usage)
	}
	if *showVersion {
		printVersion()
		return nil
	}
	if missing := missingFlags(*listen, *database, *maxConnections, *maxScans); len(missing) > 0 {
		return fmt.Errorf("%s required and not given; %s", strings.Join(missing, ", "), usage)
	}
	config, err := poolConfig(*database, *maxConnections)
	if err != nil {
		return err
	}
	scans, err := newScans(*maxScans, config.MaxConns)
	if err != nil {
		return err
	}
	s, err := openStore(context.Background(), config)
	if err != nil {
		return err
	}
	defer s.close()
	return serveUntilStopped(s, &http.Server{Addr: *listen, Handler: newHandler(s, scans), ReadHeaderTimeout: headerWait})
}

// headerWait is how long a client may take to send the head of its
// request. One that connects and sends nothing would otherwise hold its
// connection for as long as it likes.
const headerWait = 10 * time.Second

// missingFlags names the flags that were not given. Each by its name,
// not all four whichever is missing: whoever starts it is told what to
// add.
func missingFlags(listen, database string, maxConnections, maxScans int) []string {
	flags := []struct {
		name  string
		given bool
	}{
		{"-listen", listen != ""},
		{"-database", database != ""},
		{"-max-connections", maxConnections != 0},
		{"-max-scans", maxScans != 0},
	}
	var missing []string
	for _, f := range flags {
		if !f.given {
			missing = append(missing, f.name)
		}
	}
	return missing
}

// serveUntilStopped serves the requests and makes the records searchable
// until SIGINT or SIGTERM. Making them searchable is waited for before
// the store is closed: a batch that is cut short is rolled back, and its
// hosts wait for the next start.
func serveUntilStopped(s *store, server *http.Server) error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	var searchable sync.WaitGroup
	searchable.Go(func() { s.makeSearchable(ctx) })
	err := serve(ctx, server)
	stop()
	searchable.Wait()
	return err
}

// poolConfig is how the connections to the PostgreSQL are made, at most
// max of them. Asked for, not left to what the driver takes when it is
// not said: the connections of every facts-inventory that runs come out
// of the one PostgreSQL's. By the flag alone: a number in the URL too
// would leave which of the two holds to be found out.
func poolConfig(database string, max int) (*pgxpool.Config, error) {
	if strings.Contains(database, "pool_max_conns") {
		return nil, errors.New("-database must not say pool_max_conns; -max-connections says how many connections this process takes")
	}
	if max < 1 {
		return nil, fmt.Errorf("-max-connections is %d and must be at least 1", max)
	}
	config, err := pgxpool.ParseConfig(database)
	if err != nil {
		return nil, fmt.Errorf("-database: %w", err)
	}
	config.MaxConns = int32(max)
	return config, nil
}

// serve runs until ctx is done, then gives the
// requests in flight 30 seconds to finish: a host that is sending gets
// its answer, and a stop is not held up for as long as the records of
// every host take to send.
func serve(ctx context.Context, server *http.Server) error {
	errc := make(chan error, 1)
	go func() { errc <- server.ListenAndServe() }()
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	err := server.Shutdown(shutdown)
	// Closed, not left to run on: a request still in flight holds its
	// connection to the PostgreSQL, and closing the store waits for it.
	server.Close()
	return err
}
