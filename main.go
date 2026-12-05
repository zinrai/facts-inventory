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
	maxScans := flag.Int("max-scans", 0, "serve at most `N` scans at once, fewer than -max-connections")
	showVersion := flag.Bool("version", false, "print the version and exit")
	flag.Parse()
	if flag.NArg() > 0 {
		return fmt.Errorf("unexpected arguments %q; %s", flag.Args(), usage)
	}
	if *showVersion {
		printVersion()
		return nil
	}
	if *listen == "" || *database == "" || *maxConnections == 0 || *maxScans == 0 {
		return fmt.Errorf("-listen, -database, -max-connections and -max-scans are required; %s", usage)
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
	return serve(&http.Server{Addr: *listen, Handler: newHandler(s, scans), ReadHeaderTimeout: 10 * time.Second})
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

// serve runs until SIGINT or SIGTERM, then gives the requests in flight
// 30 seconds to finish: a host that is sending gets its answer, and a
// stop is not held up for as long as the records of every host take to
// send.
func serve(server *http.Server) error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	errc := make(chan error, 1)
	go func() { errc <- server.ListenAndServe() }()
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := server.Shutdown(shutdown); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
