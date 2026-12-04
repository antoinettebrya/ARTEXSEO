// artexseo-theme-worker applies signed, verified WordPress theme artifacts
// without loading PHP or bootstrapping WordPress.
package main

import (
	"bytes"
	"context"
	"crypto/tls"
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
	Socket string               `json:"socket,omitempty"`
	Key    string               `json:"key_file"`
	Policy themeartifact.Policy `json:"policy"`
	Remote *remoteConfiguration `json:"remote,omitempty"`
}

type remoteConfiguration struct {
	Listen string `json:"listen"`
	themeartifact.RemoteScope
	TLS           themeartifact.TLSFiles `json:"tls"`
	PreviousKey   string                 `json:"previous_key_file,omitempty"`
	PreviousUntil time.Time              `json:"previous_key_valid_until,omitempty"`
}

func (config remoteConfiguration) valid() bool {
	_, port, err := net.SplitHostPort(config.Listen)
	return err == nil && port != "" && config.RemoteScope.Valid() &&
		filepath.IsAbs(config.TLS.Certificate) && filepath.IsAbs(config.TLS.Key) && filepath.IsAbs(config.TLS.CA) &&
		(config.PreviousKey == "" && config.PreviousUntil.IsZero() ||
			filepath.IsAbs(config.PreviousKey) && !config.PreviousUntil.IsZero())
}

func loadConfig(name string) (configuration, []byte, error) {
	var c configuration
	f, err := os.Open(name)
	if err != nil {
		return c, nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return c, nil, errors.New("theme worker configuration requires a private, regular file")
	}
	dec := json.NewDecoder(io.LimitReader(f, 64<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return c, nil, err
	}
	if dec.Decode(new(json.RawMessage)) != io.EOF || !filepath.IsAbs(c.Root) ||
		!filepath.IsAbs(c.Key) ||
		(c.Remote == nil && !filepath.IsAbs(c.Socket) || c.Remote != nil && (c.Socket != "" || !c.Remote.valid())) ||
		c.Policy.Site == "" || c.Policy.Theme == "" || c.Policy.Revision < 1 ||
		len(c.Policy.Files) == 0 || len(c.Policy.Routes) == 0 {
		return c, nil, errors.New("invalid theme worker configuration")
	}
	key, err := loadSigningKey(c.Key)
	return c, key, err
}

func loadSigningKey(path string) ([]byte, error) {
	if !filepath.IsAbs(path) {
		return nil, errors.New("theme worker key requires an absolute path")
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() > 128 {
		return nil, errors.New("theme worker key requires a private, regular file")
	}
	raw, err := io.ReadAll(io.LimitReader(file, 129))
	if err != nil || len(raw) > 128 {
		return nil, errors.New("invalid theme worker key")
	}
	key, err := hex.DecodeString(string(bytes.TrimSpace(raw)))
	if err != nil || len(key) != 32 {
		return nil, errors.New("invalid theme worker key")
	}
	return key, nil
}

func serve(ctx context.Context, cfg configuration, key []byte) error {
	worker := themeartifact.Store{Root: cfg.Root, Policy: cfg.Policy, Key: key}
	if err := worker.EnsureActiveReadable(); err != nil {
		return fmt.Errorf("verify active theme generation permissions: %w", err)
	}
	var listener net.Listener
	var handler http.Handler
	if cfg.Remote == nil {
		socket, lock, err := listenThemeSocket(cfg.Socket)
		if err != nil {
			return err
		}
		defer lock.Close()
		listener, handler = socket, worker.Handler()
	} else {
		remote, err := listenThemeRemote(worker, *cfg.Remote)
		if err != nil {
			return err
		}
		listener, handler = remote.listener, remote.handler
	}
	defer listener.Close()
	server := &http.Server{Handler: handler, ReadHeaderTimeout: 3 * time.Second, ReadTimeout: 8 * time.Second,
		WriteTimeout: 25 * time.Second, IdleTimeout: 30 * time.Second}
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

type remoteService struct {
	listener net.Listener
	handler  http.Handler
}

func listenThemeRemote(worker themeartifact.Store, config remoteConfiguration) (remoteService, error) {
	var service remoteService
	tlsConfig, err := themeartifact.LoadServerTLS(config.TLS)
	if err != nil {
		return service, err
	}
	var previous []themeartifact.RemoteSigningKey
	if config.PreviousKey != "" && time.Now().Before(config.PreviousUntil) {
		key, err := loadSigningKey(config.PreviousKey)
		if err != nil {
			return service, err
		}
		previous = append(previous, themeartifact.RemoteSigningKey{Key: key, ValidUntil: config.PreviousUntil})
	}
	handler, err := worker.RemoteHandler(config.RemoteScope, previous...)
	if err != nil {
		return service, err
	}
	listener, err := net.Listen("tcp", config.Listen)
	if err != nil {
		return service, err
	}
	return remoteService{listener: tls.NewListener(listener, tlsConfig), handler: handler}, nil
}

func listenThemeSocket(socket string) (*net.UnixListener, *os.File, error) {
	dir, err := os.Lstat(filepath.Dir(socket))
	if err != nil {
		return nil, nil, err
	}
	owned := func(info os.FileInfo) bool { return int(info.Sys().(*syscall.Stat_t).Uid) == os.Geteuid() }
	if !dir.IsDir() || !owned(dir) || dir.Mode().Perm()&0022 != 0 {
		return nil, nil, errors.New("theme worker socket directory must be owned and protected")
	}
	lock, err := os.OpenFile(socket+".lock", os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, nil, err
	}
	fail := func(err error) (*net.UnixListener, *os.File, error) {
		lock.Close()
		return nil, nil, err
	}
	info, err := lock.Stat()
	if err != nil {
		return fail(err)
	}
	if !info.Mode().IsRegular() || !owned(info) || info.Mode().Perm() != 0600 {
		return fail(errors.New("theme worker lock must be a private, regular file"))
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return fail(fmt.Errorf("theme worker already running or lock unavailable: %w", err))
	}
	if existing, err := os.Lstat(socket); err == nil {
		if existing.Mode().Type() != os.ModeSocket || !owned(existing) {
			return fail(errors.New("theme worker refuses to replace non-owned socket path"))
		}
		conn, err := net.DialTimeout("unix", socket, time.Second)
		if err == nil {
			conn.Close()
			return fail(errors.New("theme worker socket already in use"))
		}
		if !errors.Is(err, syscall.ECONNREFUSED) {
			return fail(err)
		}
		if err := os.Remove(socket); err != nil {
			return fail(err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fail(err)
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		return fail(err)
	}
	listener.SetUnlinkOnClose(true)
	if err := os.Chmod(socket, 0600); err != nil {
		listener.Close()
		return fail(err)
	}
	return listener, lock, nil
}

var version = "dev"

func main() {
	showVersion := flag.Bool("version", false, "print the packaged worker version and exit")
	configPath := flag.String("config", "", "theme worker JSON configuration")
	initial := flag.String("initialize-from", "", "initialize a new store from a trusted source directory and exit")
	flag.Parse()
	if *showVersion {
		fmt.Println(version)
		return
	}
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
