package generator

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"text/template"
	"time"

	"github.com/livetemplate/lvt/internal/config"
	"github.com/livetemplate/lvt/internal/kits"
)

// AuthzConfig holds configuration for authorization generation.
type AuthzConfig struct {
	ModuleName string // Module path from go.mod
	TableName  string // Users table name (e.g., "users")
}

const roleDefinition = "role TEXT NOT NULL DEFAULT 'user'"

// GenerateAuthz generates the authorization system: role migration,
// role queries, and patches the schema for sqlc. It changes nothing if it
// returns an error before it writes, or if the table has the role already.
func GenerateAuthz(projectRoot string, cfg *AuthzConfig) error {
	if cfg.TableName == "" {
		cfg.TableName = "users"
	}

	authDir := filepath.Join(projectRoot, "app", "auth")
	if _, err := os.Stat(authDir); os.IsNotExist(err) {
		return fmt.Errorf("auth system not found at %s — run 'lvt gen auth' first", authDir)
	}

	projectConfig, err := config.LoadProjectConfig(projectRoot)
	if err != nil {
		return fmt.Errorf("failed to load project config: %w", err)
	}
	kitName := projectConfig.GetKit()

	schemaPath := schemaFile(projectRoot)
	schema, err := os.ReadFile(schemaPath)
	if err != nil {
		return fmt.Errorf("failed to read schema.sql: %w", err)
	}
	patched, err := addRole(string(schema), cfg.TableName)
	if err != nil {
		return err
	}
	if patched == string(schema) {
		return nil
	}
	migration, err := renderAuthz(kitName, "authz/migration.sql.tmpl", cfg)
	if err != nil {
		return err
	}
	queries, err := renderAuthz(kitName, "authz/queries.sql.tmpl", cfg)
	if err != nil {
		return err
	}

	migrationsDir := filepath.Join(projectRoot, "database", "migrations")
	if err := os.MkdirAll(migrationsDir, 0755); err != nil {
		return fmt.Errorf("failed to create migrations directory: %w", err)
	}
	timestamp := time.Now()
	var migrationPath string
	const maxRetries = 3600
	for i := 0; i < maxRetries; i++ {
		timestampStr := timestamp.Format("20060102150405")
		migrationPath = filepath.Join(migrationsDir, fmt.Sprintf("%s_add_user_roles.sql", timestampStr))
		matches, err := filepath.Glob(filepath.Join(migrationsDir, timestampStr+"_*.sql"))
		if err != nil {
			return fmt.Errorf("failed to check for existing migrations: %w", err)
		}
		if len(matches) == 0 {
			break
		}
		timestamp = timestamp.Add(1 * time.Second)
	}

	queriesPath := filepath.Join(projectRoot, "database", "queries.sql")
	oldQueries, err := os.ReadFile(queriesPath)
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("failed to read queries.sql: %w", err)
	}
	if len(oldQueries) > 0 {
		queries = string(oldQueries) + "\n\n" + queries
	}

	for _, file := range []struct{ path, text string }{
		{migrationPath, migration}, {queriesPath, queries}, {schemaPath, patched},
	} {
		if err := os.WriteFile(file.path, []byte(file.text), 0644); err != nil {
			return fmt.Errorf("failed to write %s: %w", filepath.Base(file.path), err)
		}
	}
	return nil
}

func renderAuthz(kitName, name string, cfg *AuthzConfig) (string, error) {
	content, err := kits.DefaultLoader().LoadKitTemplate(kitName, name)
	if err != nil {
		return "", fmt.Errorf("failed to load %s: %w", name, err)
	}
	tmpl, err := template.New(name).Funcs(template.FuncMap{"singular": singularize}).Parse(string(content))
	if err != nil {
		return "", fmt.Errorf("failed to parse %s: %w", name, err)
	}
	var out strings.Builder
	if err := tmpl.Execute(&out, cfg); err != nil {
		return "", fmt.Errorf("failed to execute %s: %w", name, err)
	}
	return out.String(), nil
}

func schemaFile(projectRoot string) string {
	return filepath.Join(projectRoot, "database", "schema.sql")
}

// HasRole reports whether table has the role column in schema.sql, which
// GenerateAuthz adds. It gives an error if schema.sql has no such table.
func HasRole(projectRoot, table string) (bool, error) {
	schema, err := os.ReadFile(schemaFile(projectRoot))
	if err != nil {
		return false, fmt.Errorf("failed to read schema.sql: %w", err)
	}
	columns, _, err := tableColumns(string(schema), table)
	return roleColumn.MatchString(columns), err
}

// addRole adds the role column to a table of schema, so that sqlc generates
// the correct struct. A table that has the column stays as it is.
func addRole(schema, table string) (string, error) {
	columns, start, err := tableColumns(schema, table)
	if err != nil || roleColumn.MatchString(columns) {
		return schema, err
	}
	m := createdAtColumn.FindStringSubmatchIndex(columns)
	if m == nil {
		return "", fmt.Errorf("the table %s in schema.sql has no column created_at, which the role queries need", table)
	}
	at := start + m[2]
	space := schema[len(strings.TrimRight(schema[:at], " \t\r\n")):at]
	return schema[:at] + roleDefinition + "," + space + schema[at:], nil
}

var (
	sqlText         = regexp.MustCompile(`(?s)'[^']*'|--[^\n]*|/\*.*?\*/`)
	roleColumn      = regexp.MustCompile("(?im)(?:^|,)\\s*[\"`\\[]?role[\"`\\]]?\\s")
	createdAtColumn = regexp.MustCompile("(?im)(?:^|,)\\s*([\"`\\[]?created_at[\"`\\]]?\\s)")
)

// tableColumns returns the text between the brackets of CREATE TABLE for
// table, and where it starts in schema. Spaces replace comments and strings.
func tableColumns(schema, table string) (string, int, error) {
	code := sqlText.ReplaceAllStringFunc(schema, func(s string) string { return strings.Repeat(" ", len(s)) })
	create := regexp.MustCompile("(?i)CREATE\\s+TABLE\\s+(?:IF\\s+NOT\\s+EXISTS\\s+)?[\"`\\[]?" + regexp.QuoteMeta(table) + "[\"`\\]]?\\s*\\(")
	if m := create.FindStringIndex(code); m != nil {
		depth := 1
		for i, c := range code[m[1]:] {
			switch c {
			case '(':
				depth++
			case ')':
				depth--
			}
			if depth == 0 {
				return code[m[1] : m[1]+i], m[1], nil
			}
		}
	}
	return "", 0, fmt.Errorf("could not find the table %s in schema.sql", table)
}
