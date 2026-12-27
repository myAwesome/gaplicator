package generator

import (
	"strings"
	"testing"
)

func nodeTestConfig() *Config {
	timestamps := true
	return &Config{
		App:      AppConfig{Name: "myapp", Port: 8080, Server: "node"},
		Database: DatabaseConfig{Driver: "postgres", Host: "localhost", Port: 5432, Name: "mydb", User: "postgres", Password: "secret"},
		Models: []Model{
			{Name: "users", Fields: []Field{{Name: "email", Type: "varchar(255)", Required: true, Unique: true}}},
			{Name: "posts", Timestamps: &timestamps, Fields: []Field{
				{Name: "status", Type: "enum", Values: []string{"draft", "published"}, Default: "draft"},
				{Name: "pinned", Type: "boolean", Default: false},
				{Name: "views", Type: "int", Default: 0, Index: true},
				{Name: "author_id", Type: "int", References: "users.id", Required: true},
				{Name: "editor_id", Type: "int", References: "users.id"},
			}},
			{Name: "tags", ManyToMany: []string{"posts"}, Fields: []Field{{Name: "name", Type: "varchar(100)", Required: true}}},
		},
	}
}

func assertContains(t *testing.T, out string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}

func prismaModelBlock(t *testing.T, schema, name string) string {
	t.Helper()
	_, rest, ok := strings.Cut(schema, "model "+name+" {")
	if !ok {
		t.Fatalf("model %s not found in:\n%s", name, schema)
	}
	block, _, _ := strings.Cut(rest, "\n}")
	return block
}

func mustPrismaSchema(t *testing.T, cfg *Config) string {
	t.Helper()
	out, err := GenerateNodePrismaSchema(cfg)
	if err != nil {
		t.Fatalf("GenerateNodePrismaSchema: %v", err)
	}
	return out
}

func TestNodePrismaSchema_Defaults(t *testing.T) {
	assertContains(t, mustPrismaSchema(t, nodeTestConfig()),
		`status  String? @default("draft")`,
		`pinned  Boolean? @default(false)`,
		`views  Int? @default(0)`,
		`@@index([views])`,
	)
}

func TestNodePrismaSchema_ForeignKeys(t *testing.T) {
	out := mustPrismaSchema(t, nodeTestConfig())
	if strings.Contains(out, "[][]") {
		t.Errorf("doubled list marker in:\n%s", out)
	}
	assertContains(t, prismaModelBlock(t, out, "Post"),
		`author_id  Int`,
		`author  User @relation("posts_author_id", fields: [author_id], references: [id])`,
		`editor  User? @relation("posts_editor_id", fields: [editor_id], references: [id])`,
	)
	// Two keys to the same model need two distinct back-relations.
	assertContains(t, prismaModelBlock(t, out, "User"),
		`posts  Post[] @relation("posts_author_id")`,
		`posts_editor_id  Post[] @relation("posts_editor_id")`,
	)
}

func TestNodePrismaSchema_ManyToManyOnBothSides(t *testing.T) {
	cfg := nodeTestConfig()
	check := func() {
		t.Helper()
		out := mustPrismaSchema(t, cfg)
		assertContains(t, prismaModelBlock(t, out, "Tag"), `posts  Post[] @relation("posts_tags")`)
		assertContains(t, prismaModelBlock(t, out, "Post"), `tags  Tag[] @relation("posts_tags")`)
		if n := strings.Count(out, `@relation("posts_tags")`); n != 2 {
			t.Errorf("expected 2 relation fields, got %d in:\n%s", n, out)
		}
	}
	check()
	cfg.Models[1].ManyToMany = []string{"tags"} // declared on both models
	check()
}

func TestNodePrismaSchema_NativeTypes(t *testing.T) {
	cfg := nodeTestConfig()
	cfg.Models = []Model{{Name: "items", Fields: []Field{
		{Name: "body", Type: "text"},
		{Name: "price", Type: "decimal(10,2)"},
		{Name: "ref", Type: "uuid"},
	}}}
	assertContains(t, mustPrismaSchema(t, cfg), "@db.Text", "@db.Decimal(10,2)", "@db.Uuid")
	cfg.Database.Driver = "mysql"
	assertContains(t, mustPrismaSchema(t, cfg), `provider = "mysql"`, "@db.VarChar(36)")
}

// The React client sends and reads snake_case names.
func TestNodeRoutes_SnakeCaseFields(t *testing.T) {
	out, err := GenerateNodeRoutes(nodeTestConfig())
	if err != nil {
		t.Fatalf("GenerateNodeRoutes: %v", err)
	}
	assertContains(t, out, "req.query.author_id", "'created_at'")
	if strings.Contains(out, "authorId") {
		t.Error("routes.js must not use camelCase field names")
	}
}

func TestGenerateEnv_DatabaseURL(t *testing.T) {
	cfg := nodeTestConfig()
	cfg.Database.Password = "p@ss $1"
	env := func() string {
		out, err := GenerateEnv(cfg)
		if err != nil {
			t.Fatalf("GenerateEnv: %v", err)
		}
		return out
	}
	assertContains(t, env(), `DATABASE_URL="postgresql://postgres:p%40ss%20%241@localhost:5432/mydb"`)

	cfg.Database.Driver, cfg.Database.Port = "mysql", 3306
	assertContains(t, env(), `DATABASE_URL="mysql://`, `@localhost:3306/mydb"`)

	cfg.App.Server = "go"
	if strings.Contains(env(), "DATABASE_URL") {
		t.Error("DATABASE_URL is only for the Node backend")
	}
}

func TestNodeDevScript_InstallsBeforePrisma(t *testing.T) {
	out, err := GenerateNodeDevScript(nodeTestConfig())
	if err != nil {
		t.Fatalf("GenerateNodeDevScript: %v", err)
	}
	install, push := strings.Index(out, "npm install"), strings.Index(out, "npx prisma db push")
	if install < 0 || push < 0 || install > push {
		t.Errorf("npm install must run before prisma db push:\n%s", out)
	}
}

func TestNodeAuth_PasswordNotExposed(t *testing.T) {
	cfg := nodeTestConfig()
	cfg.Auth = &AuthConfig{Model: "users"}
	cfg.Models[0].Fields = append(cfg.Models[0].Fields, Field{Name: "password", Type: "varchar(255)", Required: true})

	routes, err := GenerateNodeRoutes(cfg)
	if err != nil {
		t.Fatalf("GenerateNodeRoutes: %v", err)
	}
	if strings.Contains(routes, "password") {
		t.Error("routes.js must not search, filter or sort by password")
	}

	index, err := GenerateNodeIndex(cfg)
	if err != nil {
		t.Fatalf("GenerateNodeIndex: %v", err)
	}
	assertContains(t, index, "registerRoutes(api, protectPasswords(prisma))", "registerAuthRoutes(app, prisma)")

	auth, err := GenerateNodeAuth(cfg)
	if err != nil {
		t.Fatalf("GenerateNodeAuth: %v", err)
	}
	assertContains(t, auth, "password: { needs: {}, compute: () => undefined }")

	// Without auth, "password" is an ordinary field.
	cfg.Auth = nil
	if routes, _ = GenerateNodeRoutes(cfg); !strings.Contains(routes, "password") {
		t.Error("password must stay filterable without auth")
	}
}
