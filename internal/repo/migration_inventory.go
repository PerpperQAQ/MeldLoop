package repo

import (
	"fmt"
	"gorm.io/gorm"
)

type migrationInventory struct {
	tables           map[string]bool
	columns, indexes map[string]map[string]bool
}

func (s *migrationInventory) hasTable(table string) bool { return s != nil && s.tables[table] }
func (s *migrationInventory) hasColumn(table, column string) bool {
	return s != nil && s.columns[table][column]
}
func (s *migrationInventory) hasIndex(table, index string) bool {
	return s != nil && s.indexes[table][index]
}

func readMigrationInventory(db *gorm.DB, stage func(string, string)) (*migrationInventory, error) {
	if db.Dialector.Name() != "mysql" {
		return nil, nil
	}
	s := &migrationInventory{tables: map[string]bool{}, columns: map[string]map[string]bool{}, indexes: map[string]map[string]bool{}}
	var database string
	stage("schema_database", "")
	if err := db.Raw("SELECT DATABASE()").Scan(&database).Error; err != nil {
		return nil, fmt.Errorf("schema database: %w", err)
	}
	if database == "" {
		return nil, fmt.Errorf("schema database is empty")
	}
	var tables []struct{ TableName string }
	stage("schema_tables", "")
	if err := db.Raw("SELECT TABLE_NAME AS table_name FROM information_schema.tables WHERE TABLE_SCHEMA=? AND TABLE_TYPE='BASE TABLE'", database).Scan(&tables).Error; err != nil {
		return nil, fmt.Errorf("schema tables: %w", err)
	}
	for _, r := range tables {
		s.tables[r.TableName] = true
	}
	var columns []struct{ TableName, ColumnName string }
	stage("schema_columns", "")
	if err := db.Raw("SELECT TABLE_NAME AS table_name, COLUMN_NAME AS column_name FROM information_schema.columns WHERE TABLE_SCHEMA=?", database).Scan(&columns).Error; err != nil {
		return nil, fmt.Errorf("schema columns: %w", err)
	}
	for _, r := range columns {
		if s.columns[r.TableName] == nil {
			s.columns[r.TableName] = map[string]bool{}
		}
		s.columns[r.TableName][r.ColumnName] = true
	}
	var indexes []struct{ TableName, IndexName string }
	stage("schema_indexes", "")
	if err := db.Raw("SELECT DISTINCT TABLE_NAME AS table_name, INDEX_NAME AS index_name FROM information_schema.statistics WHERE TABLE_SCHEMA=?", database).Scan(&indexes).Error; err != nil {
		return nil, fmt.Errorf("schema indexes: %w", err)
	}
	for _, r := range indexes {
		if s.indexes[r.TableName] == nil {
			s.indexes[r.TableName] = map[string]bool{}
		}
		s.indexes[r.TableName][r.IndexName] = true
	}
	return s, nil
}
