package main

import (
	"context"
	"errors"
	"flag"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"repubg.local/server/internal/nativecontrol"
)

func main() {
	port := flag.Int("port", 28162, "loopback HTTP control port")
	worker := flag.String("worker", "", "absolute path to an authorized native game worker")
	flag.Parse()
	if *port < 1 || *port > 65535 {
		log.Fatal("port must be 1–65535")
	}
	provider, err := nativecontrol.NewProcessProvider(*worker, flag.Args()...)
	if err != nil {
		log.Fatal(err)
	}
	ln, err := net.Listen("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(*port)))
	if err != nil {
		log.Fatal(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	srv := &http.Server{Handler: provider, ReadHeaderTimeout: 2 * time.Second, ReadTimeout: 5 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: 30 * time.Second}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ln) }()
	log.Printf("room control listening on http://%s (not a game endpoint)", ln.Addr())
	select {
	case <-ctx.Done():
		shut, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		provider.Close()
		if err := srv.Shutdown(shut); err != nil {
			log.Print(err)
		}
		<-done
	case err := <-done:
		provider.Close()
		if !errors.Is(err, http.ErrServerClosed) {
			log.Fatal(err)
		}
	}
}
