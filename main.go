package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

const usage = "usage: facts-inventory -listen ADDR -database URL | facts-inventory -version"

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	listen := flag.String("listen", "", "listen on `ADDR`, such as 127.0.0.1:8080")
	database := flag.String("database", "", "keep the records in the PostgreSQL database at `URL`, without its password")
	showVersion := flag.Bool("version", false, "print the version and exit")
	flag.Parse()
	if flag.NArg() > 0 {
		return fmt.Errorf("unexpected arguments %q; %s", flag.Args(), usage)
	}
	if *showVersion {
		printVersion()
		return nil
	}
	if *listen == "" || *database == "" {
		return fmt.Errorf("-listen and -database are required; %s", usage)
	}

	config, err := pgxpool.ParseConfig(*database)
	if err != nil {
		return fmt.Errorf("-database: %w", err)
	}
	s, err := openStore(context.Background(), config)
	if err != nil {
		return err
	}
	defer s.close()
	return serve(&http.Server{Addr: *listen, Handler: newHandler(s), ReadHeaderTimeout: 10 * time.Second})
}

// serve runs until SIGINT or SIGTERM, then lets the requests in flight
// finish, so that systemctl stop does not cut a POST between its writes.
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
