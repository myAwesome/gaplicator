package generator

import (
	"fmt"
	"strconv"
	"strings"
	"text/template"
)

// ── package.json ──────────────────────────────────────────────────────────────

func GenerateNodePackageJSON(cfg *Config) (string, error) {
	data := struct {
		AppName string
		HasAuth bool
	}{AppName: cfg.App.Name, HasAuth: cfg.Auth != nil}
	var buf strings.Builder
	if err := template.Must(template.New("node_package_json").Parse(nodePackageJSONTmpl)).Execute(&buf, data); err != nil {
		return "", fmt.Errorf("execute node_package_json template: %w", err)
	}
	return buf.String(), nil
}

// ── index.js ──────────────────────────────────────────────────────────────────

func GenerateNodeIndex(cfg *Config) (string, error) {
	data := struct {
		Port    int
		HasAuth bool
	}{Port: cfg.App.Port, HasAuth: cfg.Auth != nil}
	var buf strings.Builder
	if err := template.Must(template.New("node_index_js").Parse(nodeIndexJSTmpl)).Execute(&buf, data); err != nil {
		return "", fmt.Errorf("execute node_index_js template: %w", err)
	}
	return buf.String(), nil
}

// ── routes.js ─────────────────────────────────────────────────────────────────

type nodeFilterColumn struct {
	Name      string
	IsNumeric bool
	IsBool    bool
}

type nodeM2MRelation struct {
	Field     string // model name        e.g. "tags"
	ModelName string // PascalCase        e.g. "Tag"
	IdsField  string // e.g. "tag_ids"
	JoinTable string
}

type nodeModelData struct {
	Name           string
	CamelName      string
	SortColumns    []string
	SearchColumns  []string
	FilterColumns  []nodeFilterColumn
	HasM2M         bool
	M2MRelations   []nodeM2MRelation
	HasPlainFields bool
}

type nodeRoutesData struct {
	Models []nodeModelData
	IsPg   bool
}

// prismaClientName returns the PrismaClient property for a model: Prisma
// lowercases the first letter of the schema model name (BlogPost → blogPost).
func prismaClientName(modelName string) string {
	structName := toPascalCase(toSingular(modelName))
	if structName == "" {
		return ""
	}
	return strings.ToLower(structName[:1]) + structName[1:]
}

func buildNodeRouteData(models []Model, isMySQL bool, auth *AuthConfig) nodeRoutesData {
	nodeModels := make([]nodeModelData, 0, len(models))
	for _, m := range models {
		sortCols := []string{"id"}
		if modelHasTimestamps(m) {
			sortCols = append(sortCols, "created_at", "updated_at")
		}
		var searchCols []string
		var filterCols []nodeFilterColumn
		for _, f := range m.Fields {
			if auth != nil && m.Name == auth.Model && f.Name == "password" {
				continue // searching or sorting by the hash would leak it
			}
			sortCols = append(sortCols, f.Name)
			lower := strings.ToLower(f.Type)
			isText := strings.HasPrefix(lower, "text") || strings.HasPrefix(lower, "varchar") || strings.HasPrefix(lower, "char")
			if isText {
				searchCols = append(searchCols, f.Name)
			}
			isNum := lower == "int" || lower == "bigint" || lower == "smallint" ||
				lower == "float" || lower == "double" || strings.HasPrefix(lower, "decimal") ||
				f.References != ""
			isBool := lower == "boolean" || lower == "bool"
			filterCols = append(filterCols, nodeFilterColumn{
				Name:      f.Name,
				IsNumeric: isNum,
				IsBool:    isBool,
			})
		}
		var m2mRels []nodeM2MRelation
		for _, other := range m.ManyToMany {
			jt := joinTableName(m.Name, other)
			otherStruct := toPascalCase(toSingular(other))
			m2mRels = append(m2mRels, nodeM2MRelation{
				Field:     other,
				ModelName: otherStruct,
				IdsField:  toSingular(other) + "_ids",
				JoinTable: jt,
			})
		}
		nodeModels = append(nodeModels, nodeModelData{
			Name:           m.Name,
			CamelName:      prismaClientName(m.Name),
			SortColumns:    sortCols,
			SearchColumns:  searchCols,
			FilterColumns:  filterCols,
			HasM2M:         len(m2mRels) > 0,
			M2MRelations:   m2mRels,
			HasPlainFields: len(m.Fields) > 0,
		})
	}
	return nodeRoutesData{Models: nodeModels, IsPg: !isMySQL}
}

func GenerateNodeRoutes(cfg *Config) (string, error) {
	data := buildNodeRouteData(cfg.Models, cfg.Database.Driver == "mysql", cfg.Auth)
	var buf strings.Builder
	if err := template.Must(template.New("node_routes_js").Parse(nodeRoutesJSTmpl)).Execute(&buf, data); err != nil {
		return "", fmt.Errorf("execute node_routes_js template: %w", err)
	}
	return buf.String(), nil
}

// ── auth.js ───────────────────────────────────────────────────────────────────

func GenerateNodeAuth(cfg *Config) (string, error) {
	if cfg.Auth == nil {
		return "", fmt.Errorf("auth config is not set")
	}
	var authModel Model
	for _, m := range cfg.Models {
		if m.Name == cfg.Auth.Model {
			authModel = m
			break
		}
	}
	identityField := detectIdentityField(authModel)
	data := struct {
		IdentityField string
		ModelCamel    string
	}{
		IdentityField: identityField,
		ModelCamel:    prismaClientName(authModel.Name),
	}
	var buf strings.Builder
	if err := template.Must(template.New("node_auth_js").Parse(nodeAuthJSTmpl)).Execute(&buf, data); err != nil {
		return "", fmt.Errorf("execute node_auth_js template: %w", err)
	}
	return buf.String(), nil
}

// ── prisma/schema.prisma ──────────────────────────────────────────────────────

type prismaFieldData struct {
	Name       string
	PrismaType string
	Attrs      []string
}

type prismaModelData struct {
	StructName    string
	TableName     string
	HasTimestamps bool
	Fields        []prismaFieldData
	Indexes       []string
}

type prismaSchemaData struct {
	DBProvider string
	Models     []prismaModelData
}

// sqlTypeToPrisma maps a config type to a Prisma scalar and its native @db type
// (empty when Prisma's default column type is already right).
func sqlTypeToPrisma(sqlType string, isMySQL bool) (prismaType, dbAttr string) {
	lower := strings.ToLower(sqlType)
	args := ""
	if i := strings.Index(lower, "("); i >= 0 {
		args = lower[i:]
	}
	switch {
	case strings.HasPrefix(lower, "varchar"):
		return "String", "@db.VarChar" + args
	case strings.HasPrefix(lower, "char"):
		return "String", "@db.Char" + args
	case lower == "text":
		return "String", "@db.Text"
	case lower == "uuid":
		if isMySQL {
			return "String", "@db.VarChar(36)"
		}
		return "String", "@db.Uuid"
	case lower == "int":
		return "Int", ""
	case lower == "smallint":
		return "Int", "@db.SmallInt"
	case lower == "bigint":
		return "BigInt", ""
	case lower == "boolean", lower == "bool":
		return "Boolean", ""
	case lower == "date":
		return "DateTime", "@db.Date"
	case lower == "datetime", lower == "timestamp":
		return "DateTime", ""
	case lower == "float", lower == "double":
		return "Float", ""
	case strings.HasPrefix(lower, "decimal"):
		return "Decimal", "@db.Decimal" + args
	default:
		return "String", ""
	}
}

// prismaDefault renders a config default as a Prisma literal: strings are quoted,
// numbers and booleans are not.
func prismaDefault(v any, prismaType string) string {
	switch prismaType {
	case "String", "DateTime":
		return strconv.Quote(fmt.Sprint(v))
	default:
		return fmt.Sprint(v)
	}
}

// prismaNames hands out field names that are unique within one Prisma model.
type prismaNames map[string]bool

func (n prismaNames) pick(candidates ...string) string {
	for _, c := range candidates {
		if !n[c] {
			n[c] = true
			return c
		}
	}
	base := candidates[len(candidates)-1]
	for i := 2; ; i++ {
		if c := fmt.Sprintf("%s_%d", base, i); !n[c] {
			n[c] = true
			return c
		}
	}
}

func GenerateNodePrismaSchema(cfg *Config) (string, error) {
	isMySQL := cfg.Database.Driver == "mysql"
	dbProvider := "postgresql"
	if isMySQL {
		dbProvider = "mysql"
	}

	index := make(map[string]int, len(cfg.Models))
	names := make([]prismaNames, len(cfg.Models))
	models := make([]prismaModelData, len(cfg.Models))

	// 1. Scalar fields. Their names are the API contract, so they are taken first.
	for i, m := range cfg.Models {
		index[m.Name] = i
		names[i] = prismaNames{"id": true, "created_at": true, "updated_at": true, "deleted_at": true}
		models[i] = prismaModelData{
			StructName:    toPascalCase(toSingular(m.Name)),
			TableName:     m.Name,
			HasTimestamps: modelHasTimestamps(m),
		}
		for _, f := range m.Fields {
			names[i][f.Name] = true

			pt, dbAttr := sqlTypeToPrisma(f.Type, isMySQL)
			if strings.HasSuffix(f.References, ".id") {
				pt, dbAttr = "Int", "" // must match the type of the generated id
			}
			var attrs []string
			if f.Default != nil {
				attrs = append(attrs, "@default("+prismaDefault(f.Default, pt)+")")
			}
			if f.Unique {
				attrs = append(attrs, "@unique")
			}
			if dbAttr != "" {
				attrs = append(attrs, dbAttr)
			}
			if !f.Required {
				pt += "?"
			}
			models[i].Fields = append(models[i].Fields, prismaFieldData{Name: f.Name, PrismaType: pt, Attrs: attrs})
			if f.Index && !f.Unique {
				models[i].Indexes = append(models[i].Indexes, f.Name)
			}
		}
	}

	addRelation := func(i int, prismaType, attr string, candidates ...string) {
		models[i].Fields = append(models[i].Fields, prismaFieldData{
			Name:       names[i].pick(candidates...),
			PrismaType: prismaType,
			Attrs:      []string{attr},
		})
	}

	// 2. Many-to-many. Prisma needs the relation on both sides; the declaring side
	// goes first because routes.js refers to it by the other model's name.
	declared := map[string]bool{}
	for i, m := range cfg.Models {
		for _, other := range m.ManyToMany {
			declared[m.Name+"."+other] = true
			addRelation(i, toPascalCase(toSingular(other))+"[]",
				fmt.Sprintf("@relation(%q)", joinTableName(m.Name, other)), other)
		}
	}
	for i, m := range cfg.Models {
		for _, other := range m.ManyToMany {
			j, ok := index[other]
			if !ok || declared[other+"."+m.Name] {
				continue
			}
			addRelation(j, models[i].StructName+"[]",
				fmt.Sprintf("@relation(%q)", joinTableName(m.Name, other)), m.Name)
		}
	}

	// 3. Foreign keys, with the back-relation on the referenced model. Relations are
	// always named, so several keys to one model (or to itself) stay unambiguous.
	for i, m := range cfg.Models {
		for _, f := range m.Fields {
			refModel, refField, ok := strings.Cut(f.References, ".")
			if !ok {
				continue
			}
			j, ok := index[refModel]
			if !ok {
				continue
			}
			relName := m.Name + "_" + f.Name
			relType := models[j].StructName
			if !f.Required {
				relType += "?"
			}
			addRelation(i, relType,
				fmt.Sprintf("@relation(%q, fields: [%s], references: [%s])", relName, f.Name, refField),
				strings.TrimSuffix(f.Name, "_id"), toSingular(refModel), f.Name+"_ref")
			addRelation(j, models[i].StructName+"[]",
				fmt.Sprintf("@relation(%q)", relName), m.Name, relName)
		}
	}

	data := prismaSchemaData{DBProvider: dbProvider, Models: models}
	var buf strings.Builder
	if err := template.Must(template.New("node_prisma_schema").Parse(nodePrismaSchmaTmpl)).Execute(&buf, data); err != nil {
		return "", fmt.Errorf("execute node_prisma_schema template: %w", err)
	}
	return buf.String(), nil
}

// ── dev.sh (node variant) ─────────────────────────────────────────────────────

func GenerateNodeDevScript(cfg *Config) (string, error) {
	data := struct {
		Port    int
		IsMySQL bool
	}{Port: cfg.App.Port, IsMySQL: cfg.Database.Driver == "mysql"}
	var buf strings.Builder
	if err := template.Must(template.New("node_dev_sh").Parse(nodeDevShTmpl)).Execute(&buf, data); err != nil {
		return "", fmt.Errorf("execute node_dev_sh template: %w", err)
	}
	return buf.String(), nil
}
