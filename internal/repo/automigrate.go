package repo

import (
	"agentflow/internal/domain"
	"fmt"

	"gorm.io/gorm"
)

// autoMigrateIncremental completes every incremental DDL the running database
// is missing (columns, tables, indexes) using gorm's Migrator. Unlike a full
// AutoMigrate — which would also ALTER existing columns to match model
// defaults (e.g. rewriting JSON columns to longblob) — this only ever ADDS
// what is absent, so a production schema migrated by the master binary is
// left untouched except for genuinely missing objects.
//
// The runs.repositories / run_artifacts.repository_dir / runs.pause_requested
// / runs.human_context / runs.cancel_requested / runs.sandbox_id additions
// from the master migrations are all covered here, which removes any
// dependency on schema_migrations marker IDs.
func autoMigrateIncremental(db *gorm.DB) error {
	return autoMigrateIncrementalObserved(db, func(string, string) {})
}

func autoMigrateIncrementalObserved(db *gorm.DB, stage func(string, string)) error {
	return autoMigrateModelsObserved(db, allModels(), stage)
}

func autoMigrateModelsObserved(db *gorm.DB, models []any, stage func(string, string)) error {
	m := db.Migrator()
	// Inspect MySQL's existing schema in four queries, rather than two network
	// round trips for every field/index. Absent objects are still checked again
	// immediately before additive DDL; existing definitions are never rewritten.
	inventory, err := readMigrationInventory(db, stage)
	if err != nil {
		return err
	}
	for _, model := range models {
		name := fmt.Sprintf("%T", model)
		stage("parse_schema", name)
		stmt := &gorm.Statement{DB: db}
		if err := stmt.Parse(model); err != nil {
			return fmt.Errorf("parse schema %T: %w", model, err)
		}
		stage("has_table", name)
		if !inventory.hasTable(stmt.Schema.Table) && !m.HasTable(model) {
			create := m
			// Bot chat and page feedback may contain supplementary Unicode (emoji).
			// Do not inherit a legacy database utf8mb3 default for these tables.
			if needsUTF8MB4Table(model) && db.Dialector.Name() == "mysql" {
				create = db.Set("gorm:table_options", "ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci").Migrator()
			}
			stage("create_table", name)
			if err := create.CreateTable(model); err != nil {
				return fmt.Errorf("create table %T: %w", model, err)
			}
			continue
		}
		for _, field := range stmt.Schema.Fields {
			if field.DBName == "" {
				continue
			}
			stage("has_column", stmt.Schema.Table+"."+field.DBName)
			if !inventory.hasColumn(stmt.Schema.Table, field.DBName) && !m.HasColumn(model, field.DBName) {
				stage("add_column", stmt.Schema.Table+"."+field.DBName)
				if err := m.AddColumn(model, field.DBName); err != nil {
					return fmt.Errorf("add column %T.%s: %w", model, field.DBName, err)
				}
			}
		}
		for _, index := range stmt.Schema.ParseIndexes() {
			stage("has_index", stmt.Schema.Table+"."+index.Name)
			if !inventory.hasIndex(stmt.Schema.Table, index.Name) && !m.HasIndex(model, index.Name) {
				stage("create_index", stmt.Schema.Table+"."+index.Name)
				if err := m.CreateIndex(model, index.Name); err != nil {
					return fmt.Errorf("create index %T.%s: %w", model, index.Name, err)
				}
			}
		}
	}
	return nil
}

func needsUTF8MB4Table(model any) bool {
	switch model.(type) {
	case domain.BotInteraction, pageFeedbackRow, pageFeedbackImageRow:
		return true
	}
	return false
}
