// artexseo-theme-worker applies signed, verified WordPress theme artifacts
// without loading PHP or bootstrapping WordPress.
package main

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/Autumn-27/artex/internal/wordpress/themeartifact"
)

type configuration struct {
	Root   string               `json:"root"`
	Socket string               `json:"socket"`
	Key    string               `json:"key_file"`
	Policy themeartifact.Policy `json:"policy"`
}

func loadConfig(name string) (configuration, []byte, error) {
	var c configuration
	f, err := os.Open(name)
	if err != nil {
		return c, nil, err
	}
	defer f.Close()
	dec := json.NewDecoder(io.LimitReader(f, 64<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return c, nil, err
	}
	if dec.Decode(new(json.RawMessage)) != io.EOF || !filepath.IsAbs(c.Root) ||
		!filepath.IsAbs(c.Socket) || !filepath.IsAbs(c.Key) ||
		c.Policy.Site == "" || c.Policy.Theme == "" || c.Policy.Revision < 1 ||
		len(c.Policy.Files) == 0 || len(c.Policy.Routes) == 0 {
		return c, nil, errors.New("invalid theme worker configuration")
	}
	info, err := os.Stat(c.Key)
	if err != nil {
		return c, nil, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() > 128 {
		return c, nil, errors.New("theme worker key requires a private, regular file")
	}
	raw, err := os.ReadFile(c.Key)
	if err != nil {
		return c, nil, err
	}
	key, err := hex.DecodeString(string(bytes.TrimSpace(raw)))
	if err != nil || len(key) != 32 {
		return c, nil, errors.New("invalid theme worker key")
	}
	return c, key, nil
}

func serve(ctx context.Context, cfg configuration, key []byte) error {
	socketDirectory, err := os.Stat(filepath.Dir(cfg.Socket))
	if err != nil {
		return err
	}
	if !socketDirectory.IsDir() || socketDirectory.Mode().Perm()&0022 != 0 {
		return errors.New("theme worker socket directory must be owned and protected")
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: cfg.Socket, Net: "unix"})
	if err != nil {
		return err
	}
	defer listener.Close()
	listener.SetUnlinkOnClose(true)
	if err := os.Chmod(cfg.Socket, 0600); err != nil {
		return err
	}
	worker := themeartifact.Store{Root: cfg.Root, Policy: cfg.Policy, Key: key}
	server := &http.Server{Handler: worker.Handler(), ReadHeaderTimeout: 3 * time.Second, ReadTimeout: 8 * time.Second, WriteTimeout: 25 * time.Second}
	shutdown := make(chan error, 1)
	go func() {
		<-ctx.Done()
		stop, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		shutdown <- server.Shutdown(stop)
	}()
	if err := server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return <-shutdown
}

func main() {
	configPath := flag.String("config", "", "theme worker JSON configuration")
	initial := flag.String("initialize-from", "", "initialize a new store from a trusted source directory and exit")
	flag.Parse()
	if *configPath == "" {
		flag.Usage()
		os.Exit(2)
	}
	cfg, key, err := loadConfig(*configPath)
	if err != nil {
		log.Fatal(err)
	}
	if *initial != "" {
		worker := themeartifact.Store{Root: cfg.Root, Policy: cfg.Policy, Key: key}
		if !filepath.IsAbs(*initial) {
			log.Fatal("theme source must be an absolute path")
		}
		if err := worker.Initialize(*initial); err != nil {
			log.Fatal(err)
		}
		fmt.Println("theme generation initialized")
		return
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := serve(ctx, cfg, key); err != nil {
		log.Fatal(err)
	}
}
