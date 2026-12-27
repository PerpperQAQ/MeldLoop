// Explicit operator migration command; never called by service startup.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"log"
	"os"
	"strings"

	"agentflow/internal/repo"
)

func main() {
	dsnFile := flag.String("dsn-file", "", "dedicated datasource secret file")
	migration := flag.String("migration", "", "reviewed SQL file to apply explicitly")
	expected := flag.String("sha256", "", "expected migration digest")
	flag.Parse()
	b, e := os.ReadFile(*migration)
	if e != nil {
		log.Fatal("cannot read migration")
	}
	sum := sha256.Sum256(b)
	if hex.EncodeToString(sum[:]) != *expected {
		log.Fatal("migration digest mismatch")
	}
	dsn, e := os.ReadFile(*dsnFile)
	if e != nil {
		log.Fatal("cannot read datasource configuration")
	}
	// The existing upstream Open implementation applies additive schema only;
	// no fixture, seed or data migration is executed implicitly.
	s, e := repo.Open(string(dsn))
	if e != nil {
		log.Fatal("dedicated database unavailable")
	}
	defer s.Close()
	n := 0
	for _, statement := range strings.Split(string(b), ";") {
		if strings.TrimSpace(statement) == "" {
			continue
		}
		if s.DB.Exec(statement).Error != nil {
			log.Fatal("migration statement failed; inspect dedicated schema")
		}
		n++
	}
	if e := s.PMRepo.CheckSchema(); e != nil {
		log.Fatal(e)
	}
	var version string
	s.DB.Raw("SELECT VERSION()").Scan(&version)
	json.NewEncoder(os.Stdout).Encode(map[string]any{"status": "applied", "sha256": *expected, "statements": n, "mysql_version": version})
}
