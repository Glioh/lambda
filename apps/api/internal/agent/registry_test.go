package agent

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
)

func testTool(name string) toolDescriptor {
	schema := json.RawMessage(`{"type":"object"}`)

	return toolDescriptor{
		Name: name, Version: "1", Description: "test", InputSchema: schema,
		OutputContract: "JSON", SchemaDigest: schemaDigest(schema), Backend: "native_mock",
		Capability: "mock.read", Effect: "read", RetryClass: "safe_read",
		TimeoutMillis: 1000, MaxInputBytes: 1024, MaxOutputBytes: 1024,
	}
}

func TestValidateCatalogRejectsInvalidMetadata(t *testing.T) {
	tests := map[string]func(*toolDescriptor){
		"unknown version": func(tool *toolDescriptor) { tool.Version = "2" },
		"unknown backend": func(tool *toolDescriptor) { tool.Backend = "remote" },
		"unknown effect":  func(tool *toolDescriptor) { tool.Effect = "write_everything" },
		"unknown retry":   func(tool *toolDescriptor) { tool.RetryClass = "retry_forever" },
		"invalid timeout": func(tool *toolDescriptor) { tool.TimeoutMillis = 30_001 },
		"invalid cap":     func(tool *toolDescriptor) { tool.MaxOutputBytes = maxEventPayload + 1 },
		"digest drift":    func(tool *toolDescriptor) { tool.SchemaDigest = strings.Repeat("0", 64) },
		"invalid schema": func(tool *toolDescriptor) {
			tool.InputSchema = json.RawMessage(`{"type":"array"}`)
			tool.SchemaDigest = schemaDigest(tool.InputSchema)
		},
		"unknown keyword": func(tool *toolDescriptor) {
			tool.InputSchema = json.RawMessage(`{"type":"object","$ref":"https://example.invalid/schema"}`)
			tool.SchemaDigest = schemaDigest(tool.InputSchema)
		},
		"invalid property": func(tool *toolDescriptor) {
			tool.InputSchema = json.RawMessage(`{"type":"object","properties":{"key":{"type":"array"}}}`)
			tool.SchemaDigest = schemaDigest(tool.InputSchema)
		},
		"large schema": func(tool *toolDescriptor) {
			tool.InputSchema = json.RawMessage(
				`{"type":"object","description":"` + strings.Repeat("x", maxSchemaBytes) + `"}`,
			)
			tool.SchemaDigest = schemaDigest(tool.InputSchema)
		},
		"deep schema": func(tool *toolDescriptor) {
			tool.InputSchema = json.RawMessage(
				`{"type":"object","a":{"b":{"c":{"d":{"e":{"f":{"g":{"h":{"i":{}}}}}}}}}}`,
			)
			tool.SchemaDigest = schemaDigest(tool.InputSchema)
		},
		"missing name":     func(tool *toolDescriptor) { tool.Name = "" },
		"missing contract": func(tool *toolDescriptor) { tool.OutputContract = "" },
	}
	for name, mutate := range tests {
		t.Run(name, func(t *testing.T) {
			tool := testTool("test.read")
			mutate(&tool)

			if err := validateCatalog([]toolDescriptor{tool}); err == nil {
				t.Fatal("invalid metadata accepted")
			}
		})
	}

	tool := testTool("test.read")
	if err := validateCatalog([]toolDescriptor{tool, tool}); err == nil {
		t.Fatal("duplicate name/version accepted")
	}
}

func TestValidateCatalogRejectsOversizedCatalog(t *testing.T) {
	tool := testTool("test.read")
	tool.Description = strings.Repeat("x", maxRegistryBytes)
	if err := validateCatalog([]toolDescriptor{tool}); err == nil {
		t.Fatal("oversized catalog accepted")
	}

	if err := validateCatalog(make([]toolDescriptor, 2*maxDiscoveryPage+1)); err == nil {
		t.Fatal("too many catalog entries accepted")
	}
}

func TestDiscoverPageBoundsAndScopesCursor(t *testing.T) {
	catalog := make([]toolDescriptor, 20)
	for i := range catalog {
		catalog[i] = testTool("tool." + strings.Repeat("a", i+1))
	}

	first, err := discoverPage(catalog, "run-a", "", maxDiscoveryPage)
	if err != nil || len(first.Tools) != maxDiscoveryPage || first.NextCursor == "" {
		t.Fatalf("first page=%d cursor=%q err=%v", len(first.Tools), first.NextCursor, err)
	}

	second, err := discoverPage(catalog, "run-a", first.NextCursor, maxDiscoveryPage)
	if err != nil || len(second.Tools) != maxDiscoveryPage || second.NextCursor != "" {
		t.Fatalf("second page=%d cursor=%q err=%v", len(second.Tools), second.NextCursor, err)
	}

	for _, cursor := range []string{
		base64.RawURLEncoding.EncodeToString([]byte("run-b:10:2")),
		base64.RawURLEncoding.EncodeToString([]byte("run-a:11:2")),
		base64.RawURLEncoding.EncodeToString([]byte("run-a:10:3")),
		"not-base64",
	} {
		if _, err := discoverPage(catalog, "run-a", cursor, maxDiscoveryPage); err == nil {
			t.Fatalf("invalid cursor accepted: %q", cursor)
		}
	}

	if _, err := discoverPage(catalog, "run-a", "", maxDiscoveryPage+1); err == nil {
		t.Fatal("oversized page accepted")
	}
}

func TestDiscoveredMetadataIsDeepCopied(t *testing.T) {
	catalog := fixedToolCatalog()

	page, err := discoverPage(catalog[:1], "run-a", "", 1)
	if err != nil {
		t.Fatal(err)
	}

	page.Tools[0].InputSchema[0] = 'x'

	page.Tools[0].Name = "spoofed"
	next, err := discoverPage(catalog[:1], "run-a", "", 1)
	if err != nil || next.Tools[0].Name != mockToolName || !json.Valid(next.Tools[0].InputSchema) {
		t.Fatalf("shared policy mutated: page=%+v err=%v", next, err)
	}
}

func TestAuthorizedCatalogUsesIdentityInsteadOfPosition(t *testing.T) {
	catalog := fixedToolCatalog()
	catalog[0], catalog[1] = catalog[1], catalog[0]

	allowed := authorizedCatalog(catalog, "mock-v1")
	if len(allowed) != 1 || allowed[0].Name != mockToolName {
		t.Fatalf("reordered catalog changed authority: %+v", allowed)
	}

	catalog[1].Capability = "github.issue.read"
	if len(authorizedCatalog(catalog, "mock-v1")) != 0 {
		t.Fatal("wrong capability was authorized")
	}
}

func TestDiscoverPageRejectsSilentTruncation(t *testing.T) {
	catalog := []toolDescriptor{testTool("a"), testTool("b"), testTool("c")}
	if _, err := discoverPage(catalog, "run-a", "", 1); err == nil {
		t.Fatal("page size silently omitted tools after two pages")
	}
}
