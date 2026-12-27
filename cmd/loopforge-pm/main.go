// loopforge-pm is the isolated V2 member service. It never loads .env files,
// legacy background jobs, control tokens, or a fallback router. An explicit
// private loopback candidate can install the isolated native execution service.
package main

import (
	"context"
	"crypto/rsa"
	"encoding/json"
	"flag"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"agentflow/internal/authorization"
	"agentflow/internal/coordination"
	"agentflow/internal/httpapi"
	"agentflow/internal/repo"
	"agentflow/internal/reviewbundle"
	rt "agentflow/internal/runtime"
	"github.com/gin-gonic/gin"
)

type settings struct {
	RecoveryView          *httpapi.PMRecoveryView          `json:"recovery_view"`
	DevSources            reviewbundle.DevSources          `json:"dev_sources"`
	BackupStatusDirectory string                           `json:"backup_status_directory"`
	HostedDeliveries      []reviewbundle.HostedDelivery    `json:"hosted_deliveries"`
	ReviewRegistry        string                           `json:"review_registry"`
	ImpactVerifiers       map[string]string                `json:"impact_verifiers"`
	CoordinationBatch     *repo.PMAnalysisBatch            `json:"coordination_batch"`
	Address               string                           `json:"address"`
	Origin                string                           `json:"origin"`
	Issuer                string                           `json:"issuer"`
	Audience              string                           `json:"audience"`
	KeyID                 string                           `json:"key_id"`
	PublicKeyFile         string                           `json:"public_key_file"`
	DSNFile               string                           `json:"dsn_file"`
	SessionSecretFile     string                           `json:"session_secret_file"`
	TLSCertFile           string                           `json:"tls_cert_file"`
	TLSKeyFile            string                           `json:"tls_key_file"`
	CredentialSlots       map[string]repo.PMCredentialSlot `json:"credential_slots"`
	ExecutionCandidate    *rt.LFPExecutionConfig           `json:"execution_candidate"`
}

func main() {
	coordinationKey := os.Getenv("MELDLOOP_COORDINATION_DEEPSEEK_KEY")
	_ = os.Unsetenv("MELDLOOP_COORDINATION_DEEPSEEK_KEY")
	log.Print("MeldLoop PM startup: configuration")
	path := flag.String("config", "", "explicit private configuration file")
	flag.Parse()
	b, e := os.ReadFile(*path)
	if e != nil {
		log.Fatal("cannot read PM configuration")
	}
	var c settings
	if json.Unmarshal(b, &c) != nil || c.Address == "" || c.TLSCertFile == "" || c.TLSKeyFile == "" {
		log.Fatal("invalid PM configuration")
	}
	b, e = os.ReadFile(c.PublicKeyFile)
	if e != nil {
		log.Fatal("public key unavailable")
	}
	k, e := authorization.ParsePublicKey(b)
	if e != nil {
		log.Fatal("invalid public key")
	}
	secret, e := os.ReadFile(c.SessionSecretFile)
	if e != nil {
		log.Fatal("session secret unavailable")
	}
	dsn, e := os.ReadFile(c.DSNFile)
	if e != nil {
		log.Fatal("database configuration unavailable")
	}
	if c.RecoveryView != nil {
		host, _, err := net.SplitHostPort(c.Address)
		if err != nil || net.ParseIP(host) == nil || !net.ParseIP(host).IsLoopback() || c.ExecutionCandidate != nil || c.CoordinationBatch != nil {
			log.Fatal("recovery viewer requires an isolated loopback configuration")
		}
		store, err := repo.OpenRecoveryReader(string(dsn))
		if err != nil {
			log.Fatal("recovery database unavailable")
		}
		defer store.Close()
		router, err := httpapi.NewPMRecoveryView(store, *c.RecoveryView, httpapi.PMConfig{Verifier: authorization.Verifier{Issuer: c.Issuer, Audience: c.Audience, Keys: map[string]*rsa.PublicKey{c.KeyID: k}}, Origin: c.Origin, SessionSecret: secret})
		if err != nil {
			log.Fatal("invalid recovery view")
		}
		srv := &http.Server{Addr: c.Address, Handler: router, ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 32768}
		log.Print("MeldLoop PM serving read-only recovery view")
		if err = srv.ListenAndServeTLS(c.TLSCertFile, c.TLSKeyFile); err != nil && err != http.ErrServerClosed {
			log.Fatal("recovery listener failed")
		}
		return
	}
	log.Print("MeldLoop PM startup: database")
	var dbMu sync.Mutex
	dbPhase, dbObject, dbSteps := "open", "", 0
	dbStarted, dbStepStarted := time.Now(), time.Now()
	dbDone := make(chan struct{})
	go func() {
		ticker := time.NewTicker(2 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-dbDone:
				return
			case <-ticker.C:
				dbMu.Lock()
				log.Printf("MeldLoop PM database progress: phase=%s object=%s steps=%d step_ms=%d total_ms=%d", dbPhase, dbObject, dbSteps, time.Since(dbStepStarted).Milliseconds(), time.Since(dbStarted).Milliseconds())
				dbMu.Unlock()
			}
		}
	}()
	s, e := repo.OpenObserved(string(dsn), func(phase, object string) {
		dbMu.Lock()
		dbPhase, dbObject, dbStepStarted = phase, object, time.Now()
		dbSteps++
		dbMu.Unlock()
	})
	close(dbDone)
	if e != nil {
		log.Fatalf("database startup failed: phase=%s object=%s steps=%d elapsed_ms=%d", dbPhase, dbObject, dbSteps, time.Since(dbStarted).Milliseconds())
	}
	defer s.Close()
	s.PMRepo.SetDevSources(c.DevSources)
	s.PMRepo.SetReviewRegistry(c.ReviewRegistry)
	if err := s.PMRepo.SetHostedDeliveries(c.HostedDeliveries); err != nil {
		log.Fatal(err)
	}
	if err := s.PMRepo.SetImpactVerifiers(c.ImpactVerifiers); err != nil {
		log.Fatal(err)
	}
	log.Printf("MeldLoop PM startup: database ready steps=%d elapsed_ms=%d", dbSteps, time.Since(dbStarted).Milliseconds())
	var execution *rt.LFPExecutionService
	if c.ExecutionCandidate != nil {
		host, _, err := net.SplitHostPort(c.Address)
		if err != nil || net.ParseIP(host) == nil || !net.ParseIP(host).IsLoopback() {
			log.Fatal("execution candidate requires a loopback-only listener")
		}
		info, err := os.Lstat(*path)
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
			log.Fatal("execution candidate requires private configuration")
		}
		bases := map[string]string{}
		for issue, seed := range c.ExecutionCandidate.WorkspaceSeeds {
			if _, err := os.Stat(filepath.Join(seed.Directory, ".git")); os.IsNotExist(err) {
				continue
			}
			digest, err := rt.LFPWorkspaceDigest(seed.Directory)
			if err != nil || digest != seed.Digest {
				log.Fatal("invalid registered workspace seed")
			}
			cmd := exec.Command("git", "-c", "safe.directory="+seed.Directory, "-C", seed.Directory, "rev-parse", "--verify", "HEAD^{commit}")
			raw, err := cmd.Output()
			if err != nil {
				log.Fatal("cannot resolve registered workspace commit")
			}
			bases[issue] = strings.TrimSpace(string(raw))
		}
		s.PMRepo.SetWorkspaceBases(bases)
		execution, e = rt.NewLFPExecutionService(*c.ExecutionCandidate, s.PMRepo)
		if e != nil {
			log.Fatal("execution controller startup failed")
		}
		log.Print("MeldLoop PM startup: execution recovery")
		if e = execution.Recover(); e != nil {
			log.Fatal("execution recovery unresolved; writer remains blocked")
		}
		log.Print("MeldLoop PM startup: execution recovered")
		defer func() {
			ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
			defer cancel()
			_ = execution.Close(ctx)
		}()
	}
	var wake func()
	var worker *coordination.Worker
	if c.CoordinationBatch != nil {
		worker, e = coordination.New(s.PMRepo, *c.CoordinationBatch, coordinationKey, nil)
		if e != nil {
			log.Fatal(e)
		}
		wake = worker.Wake
	}
	gin.SetMode(gin.ReleaseMode)
	router, e := httpapi.NewPM(s, httpapi.PMConfig{BackupStatusDirectory: c.BackupStatusDirectory, Verifier: authorization.Verifier{Issuer: c.Issuer, Audience: c.Audience, Keys: map[string]*rsa.PublicKey{c.KeyID: k}}, Origin: c.Origin, SessionSecret: secret, CredentialSlots: c.CredentialSlots, Execution: execution, CoordinationWake: wake})
	if e != nil {
		log.Fatal(e)
	}
	srv := &http.Server{Addr: c.Address, Handler: router, ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 32768}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if worker != nil {
		done := make(chan struct{})
		go func() { defer close(done); worker.Run(ctx) }()
		defer func() { stop(); <-done }()
	}
	go func() {
		<-ctx.Done()
		c, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(c)
	}()
	log.Printf("MeldLoop PM serving on %s", c.Origin)
	if e = srv.ListenAndServeTLS(c.TLSCertFile, c.TLSKeyFile); e != nil && e != http.ErrServerClosed {
		log.Fatal("PM listener failed")
	}
}
