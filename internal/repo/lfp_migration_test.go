package repo

import (
	"fmt"
	"os"
	"strings"
	"testing"

	mysqlDriver "github.com/go-sql-driver/mysql"
	"github.com/google/uuid"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
	"gorm.io/gorm/schema"
)

type lfpMigrationRecord struct {
	ID      uint64 `gorm:"primaryKey"`
	Payload string `gorm:"type:text"`
	Added   string `gorm:"size:32"`
	Indexed string `gorm:"size:32;index"`
}
type lfpMigrationNewTable struct {
	ID uint64 `gorm:"primaryKey"`
}

func TestLFP02SchemaInventory(t *testing.T) {
	dsn := os.Getenv("LFP_TEST_MYSQL_DSN")
	c, err := mysqlDriver.ParseDSN(dsn)
	if err != nil || c.DBName != "lfp01_test" || c.Addr != "127.0.0.1:19315" {
		t.Fatal("dedicated LFP test database required")
	}
	prefix := "lfp02_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12] + "_"
	db, err := gorm.Open(mysql.Open(dsn), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent), NamingStrategy: schema.NamingStrategy{TablePrefix: prefix}})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, _ := db.DB()
	defer sqlDB.Close()
	models := []any{lfpMigrationRecord{}, lfpMigrationNewTable{}}
	stmt := &gorm.Statement{DB: db}
	if err = stmt.Parse(models[0]); err != nil {
		t.Fatal(err)
	}
	table := stmt.Schema.Table
	// Only fresh, uniquely named test-owned tables may be changed or removed.
	for _, model := range models {
		if db.Migrator().HasTable(model) {
			t.Fatal("test table already exists")
		}
	}
	defer func() {
		for _, model := range models {
			if err := db.Migrator().DropTable(model); err != nil {
				t.Error(err)
			}
		}
	}()
	if err = db.Exec(fmt.Sprintf("CREATE TABLE `%s` (id BIGINT UNSIGNED PRIMARY KEY, payload VARCHAR(16), indexed VARCHAR(32))", table)).Error; err != nil {
		t.Fatal(err)
	}
	if err = db.Exec(fmt.Sprintf("INSERT INTO `%s` (id,payload,indexed) VALUES (1,?,?)", table), "retained", "one").Error; err != nil {
		t.Fatal(err)
	}
	run := func() {
		t.Helper()
		if err := autoMigrateModelsObserved(db, models, func(string, string) {}); err != nil {
			t.Fatal(err)
		}
	}
	run()
	if !db.Migrator().HasColumn(models[0], "added") || !db.Migrator().HasTable(models[1]) {
		t.Fatal("missing schema objects were not added")
	}
	indexes := stmt.Schema.ParseIndexes()
	if len(indexes) != 1 || !db.Migrator().HasIndex(models[0], indexes[0].Name) {
		t.Fatal("missing index was not added")
	}
	var dataType string
	if err = db.Raw("SELECT DATA_TYPE FROM information_schema.columns WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME=? AND COLUMN_NAME='payload'", table).Scan(&dataType).Error; err != nil || dataType != "varchar" {
		t.Fatal("existing column definition changed", dataType, err)
	}
	var payload string
	if err = db.Raw(fmt.Sprintf("SELECT payload FROM `%s` WHERE id=1", table)).Scan(&payload).Error; err != nil || payload != "retained" {
		t.Fatal("existing row changed", payload, err)
	}
	run() // Idempotent when nothing is missing.
	if err = db.Migrator().DropIndex(models[0], indexes[0].Name); err != nil {
		t.Fatal(err)
	}
	run() // A new Open must inspect fresh metadata, not a process-global cache.
	if !db.Migrator().HasIndex(models[0], indexes[0].Name) {
		t.Fatal("deleted index was not restored on a fresh inventory")
	}
}
