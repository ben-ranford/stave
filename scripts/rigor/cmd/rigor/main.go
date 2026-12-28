package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/printer"
	"go/token"
	"go/types"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	staveconfig "github.com/ben-ranford/stave/config"
	configschema "github.com/ben-ranford/stave/schema/config"
	"github.com/ben-ranford/stave/semantic"
)

const scriptsPath = "/scripts/"

const writeOutputHelp = "write output to path"

type goListModule struct {
	Path    string
	Version string
	Main    bool
}

type goListPackage struct {
	ImportPath string
	Dir        string
	GoFiles    []string
	Imports    []string
	Standard   bool
	Module     *goListModule
}

type sourceImporter struct {
	fset     *token.FileSet
	packages map[string]goListPackage
	checked  map[string]*types.Package
	standard types.Importer
}

func (i *sourceImporter) Import(path string) (*types.Package, error) {
	if pkg, ok := i.checked[path]; ok {
		return pkg, nil
	}

	source, ok := i.packages[path]
	if !ok {
		return i.standard.Import(path)
	}

	files := make([]*ast.File, 0, len(source.GoFiles))
	for _, name := range source.GoFiles {
		file, err := parser.ParseFile(i.fset, filepath.Join(source.Dir, name), nil, parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		files = append(files, file)
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("package %s has no Go files", path)
	}

	pkg, err := (&types.Config{Importer: i}).Check(path, i.fset, files, nil)
	if err != nil {
		return nil, err
	}
	i.checked[path] = pkg
	return pkg, nil
}

type packageInfo struct {
	ImportPath string   `json:"importPath"`
	Dir        string   `json:"dir"`
	Imports    []string `json:"imports,omitempty"`
}

type dependencyInventory struct {
	ModulePath      string          `json:"modulePath"`
	GoVersion       string          `json:"goVersion"`
	Packages        []packageInfo   `json:"packages"`
	ExternalModules []moduleInfo    `json:"externalModules"`
	ToolingModules  []toolingModule `json:"toolingModules"`
}

type moduleInfo struct {
	Path    string `json:"path"`
	Version string `json:"version,omitempty"`
}

type toolingModule struct {
	Path            string       `json:"path"`
	ModulePath      string       `json:"modulePath"`
	ExternalModules []moduleInfo `json:"externalModules"`
}

type licenseInventory struct {
	ModulePath        string          `json:"modulePath"`
	RepositoryLicense licenseFile     `json:"repositoryLicense"`
	ExternalModules   []moduleInfo    `json:"externalModules"`
	ToolingModules    []toolingModule `json:"toolingModules"`
}

type licenseFile struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

type traceabilityManifest struct {
	ModulePath           string          `json:"modulePath"`
	GoVersion            string          `json:"goVersion"`
	ConfigSchemaVersion  string          `json:"configSchemaVersion"`
	ConfigSchemaRequired []string        `json:"configSchemaRequired"`
	SemanticTreeSchema   string          `json:"semanticTreeSchemaVersion"`
	NodeIDAlgorithm      string          `json:"nodeIdAlgorithm"`
	SchemaArtifacts      []fileDigest    `json:"schemaArtifacts"`
	CommandRenderTrace   []commandRender `json:"commandRenderTrace"`
	AtlasProofMatrix     commandRender   `json:"atlasProofMatrix"`
}

type commandRender struct {
	Name   string `json:"name"`
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Bytes  int    `json:"bytes"`
}

type fileDigest struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

func main() {
	if err := run(context.Background(), os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errors.New("expected subcommand")
	}

	switch args[0] {
	case "public-api":
		return runPublicApi(ctx, args[1:])
	case "dependency-inventory":
		return runDependencyInventory(ctx, args[1:])
	case "license-inventory":
		return runLicenseInventory(ctx, args[1:])
	case "traceability":
		return runTraceability(ctx, args[1:])
	case "boundary-check":
		return boundaryCheck(ctx)
	default:
		return fmt.Errorf("unknown subcommand %q", args[0])
	}
}

func renderPublicAPI(modulePath string, pkgs []goListPackage) (string, error) {
	exported := make(map[string][]string)
	fset := token.NewFileSet()
	packageIndex := make(map[string]goListPackage, len(pkgs))
	for _, pkg := range pkgs {
		packageIndex[pkg.ImportPath] = pkg
	}
	importer := &sourceImporter{
		fset:     fset,
		packages: packageIndex,
		checked:  make(map[string]*types.Package),
		standard: importer.Default(),
	}

	for _, pkg := range pkgs {
		if pkg.ImportPath == "" || !strings.HasPrefix(pkg.ImportPath, modulePath) {
			continue
		}
		if strings.Contains(pkg.ImportPath, "/internal/") || strings.Contains(pkg.ImportPath, "/cmd/") || strings.Contains(pkg.ImportPath, scriptsPath) {
			continue
		}

		entries, err := packagePublicAPI(pkg, fset, importer)
		if err != nil {
			return "", err
		}

		sort.Strings(entries)
		exported[pkg.ImportPath] = entries
	}

	paths := make([]string, 0, len(exported))
	for path := range exported {
		paths = append(paths, path)
	}
	sort.Strings(paths)

	var out strings.Builder
	out.WriteString("# Public API inventory\n")
	fmt.Fprintf(&out, "module %s\n\n", modulePath)
	for _, path := range paths {
		fmt.Fprintf(&out, "[%s]\n", path)
		for _, entry := range exported[path] {
			out.WriteString(entry)
			out.WriteByte('\n')
		}
		out.WriteByte('\n')
	}
	return strings.TrimRight(out.String(), "\n") + "\n", nil
}

func publicValueDeclaration(label, name string, object types.Object, qualifier types.Qualifier) (string, error) {
	if object == nil {
		return "", fmt.Errorf("missing type information for exported %s %s", label, name)
	}

	typeName := types.TypeString(object.Type(), qualifier)
	switch object := object.(type) {
	case *types.Var:
		return fmt.Sprintf("var %s %s", name, typeName), nil
	case *types.Const:
		return fmt.Sprintf("const %s %s = %s", name, typeName, object.Val().ExactString()), nil
	default:
		return "", fmt.Errorf("unexpected type information for exported %s %s", label, name)
	}
}

func renderDependencyInventory(ctx context.Context) (dependencyInventory, error) {
	pkgs, err := listPackages(ctx, false)
	if err != nil {
		return dependencyInventory{}, err
	}
	deps, err := listPackages(ctx, true)
	if err != nil {
		return dependencyInventory{}, err
	}
	modulePath, err := modulePathFor(pkgs)
	if err != nil {
		return dependencyInventory{}, err
	}

	packages := make([]packageInfo, 0, len(pkgs))
	repoRoot := mustRepoRoot()
	for _, pkg := range pkgs {
		relDir, relErr := filepath.Rel(repoRoot, pkg.Dir)
		if relErr != nil {
			relDir = pkg.Dir
		}
		relDir = filepath.ToSlash(relDir)
		if relDir == "." {
			relDir = "."
		}
		packages = append(packages, packageInfo{
			ImportPath: pkg.ImportPath,
			Dir:        relDir,
			Imports:    sortedCopy(pkg.Imports),
		})
	}
	sort.Slice(packages, func(i, j int) bool { return packages[i].ImportPath < packages[j].ImportPath })

	seenModules := map[string]moduleInfo{}
	for _, dep := range deps {
		if dep.Standard || dep.Module == nil || dep.Module.Main || dep.Module.Path == modulePath {
			continue
		}
		seenModules[dep.Module.Path] = moduleInfo{Path: dep.Module.Path, Version: dep.Module.Version}
	}

	modules := make([]moduleInfo, 0, len(seenModules))
	for _, module := range seenModules {
		modules = append(modules, module)
	}
	sort.Slice(modules, func(i, j int) bool { return modules[i].Path < modules[j].Path })

	tooling, err := renderToolingModules(ctx)
	if err != nil {
		return dependencyInventory{}, err
	}
	return dependencyInventory{
		ModulePath:      modulePath,
		GoVersion:       readGoVersion(),
		Packages:        packages,
		ExternalModules: modules,
		ToolingModules:  tooling,
	}, nil
}

func renderToolingModules(ctx context.Context) ([]toolingModule, error) {
	const directory = "scripts/rigor/workflow-guard"
	deps, err := listPackagesInDir(ctx, directory, true)
	if err != nil {
		return nil, err
	}
	modulePath, err := modulePathFor(deps)
	if err != nil {
		return nil, err
	}
	seen := map[string]moduleInfo{}
	for _, dep := range deps {
		if dep.Standard || dep.Module == nil || dep.Module.Main || dep.Module.Path == modulePath {
			continue
		}
		seen[dep.Module.Path] = moduleInfo{Path: dep.Module.Path, Version: dep.Module.Version}
	}
	modules := make([]moduleInfo, 0, len(seen))
	for _, module := range seen {
		modules = append(modules, module)
	}
	sort.Slice(modules, func(i, j int) bool { return modules[i].Path < modules[j].Path })
	return []toolingModule{{Path: directory, ModulePath: modulePath, ExternalModules: modules}}, nil
}

func renderLicenseInventory(ctx context.Context) (licenseInventory, error) {
	dependencyContent, err := renderDependencyInventory(ctx)
	if err != nil {
		return licenseInventory{}, err
	}
	licenseBytes, err := os.ReadFile(filepath.Join(mustRepoRoot(), "LICENSE"))
	if err != nil {
		return licenseInventory{}, err
	}
	sum := sha256.Sum256(licenseBytes)

	return licenseInventory{
		ModulePath: dependencyContent.ModulePath,
		RepositoryLicense: licenseFile{
			Path:   "LICENSE",
			SHA256: hex.EncodeToString(sum[:]),
		},
		ExternalModules: dependencyContent.ExternalModules,
		ToolingModules:  dependencyContent.ToolingModules,
	}, nil
}

func renderTraceability(ctx context.Context) (traceabilityManifest, map[string][]byte, error) {
	pkgs, err := listPackages(ctx, false)
	if err != nil {
		return traceabilityManifest{}, nil, err
	}
	modulePath, err := modulePathFor(pkgs)
	if err != nil {
		return traceabilityManifest{}, nil, err
	}

	semanticSchema, err := readSemanticSchemaVersion()
	if err != nil {
		return traceabilityManifest{}, nil, err
	}

	renders := map[string][]byte{}
	trace := make([]commandRender, 0, 2)
	schemaArtifacts := make([]fileDigest, 0, 4)
	for _, relativePath := range []string{
		"schema/action/definition.json",
		"schema/config/config.json",
		"schema/protocol/protocol.json",
		"schema/semantic/snapshot.json",
	} {
		content, err := os.ReadFile(filepath.Join(mustRepoRoot(), relativePath))
		if err != nil {
			return traceabilityManifest{}, nil, err
		}
		sum := sha256.Sum256(content)
		schemaArtifacts = append(schemaArtifacts, fileDigest{
			Path:   relativePath,
			SHA256: hex.EncodeToString(sum[:]),
		})
	}
	sort.Slice(schemaArtifacts, func(i, j int) bool { return schemaArtifacts[i].Path < schemaArtifacts[j].Path })

	for _, command := range []struct {
		name string
		path string
	}{
		{name: "atlas", path: "./cmd/atlas"},
		{name: "lopper", path: "./cmd/lopper"},
	} {
		output, err := execCommand(ctx, "go", "run", command.path)
		if err != nil {
			return traceabilityManifest{}, nil, err
		}
		renders[command.name] = output
		sum := sha256.Sum256(output)
		trace = append(trace, commandRender{
			Name:   command.name,
			Path:   command.path,
			SHA256: hex.EncodeToString(sum[:]),
			Bytes:  len(output),
		})
	}
	sort.Slice(trace, func(i, j int) bool { return trace[i].Name < trace[j].Name })
	atlasMatrix, err := execCommand(ctx, "go", "run", "./cmd/atlas", "-matrix")
	if err != nil {
		return traceabilityManifest{}, nil, err
	}
	renders["atlas-matrix"] = atlasMatrix
	atlasMatrixSum := sha256.Sum256(atlasMatrix)
	atlasMatrixTrace := commandRender{
		Name: "atlas-proof-matrix", Path: "./cmd/atlas -matrix",
		SHA256: hex.EncodeToString(atlasMatrixSum[:]), Bytes: len(atlasMatrix),
	}

	return traceabilityManifest{
		ModulePath:           modulePath,
		GoVersion:            readGoVersion(),
		ConfigSchemaVersion:  staveconfig.Defaults().SchemaVersion,
		ConfigSchemaRequired: sortedCopy(configschema.Required),
		SemanticTreeSchema:   semanticSchema,
		NodeIDAlgorithm:      semantic.NodeIDNormalizationPolicy,
		SchemaArtifacts:      schemaArtifacts,
		CommandRenderTrace:   trace,
		AtlasProofMatrix:     atlasMatrixTrace,
	}, renders, nil
}

func boundaryCheck(ctx context.Context) error {
	pkgs, err := listPackages(ctx, false)
	if err != nil {
		return err
	}
	modulePath, err := modulePathFor(pkgs)
	if err != nil {
		return err
	}

	knownPackages := map[string]bool{}
	for _, pkg := range pkgs {
		if pkg.ImportPath != "" {
			knownPackages[pkg.ImportPath] = true
		}
	}

	violations := []string{}
	for _, pkg := range pkgs {
		if pkg.ImportPath == "" || !strings.HasPrefix(pkg.ImportPath, modulePath) {
			continue
		}
		for _, imp := range pkg.Imports {
			violations = append(violations, importViolations(pkg.ImportPath, imp, modulePath, knownPackages)...)
		}
	}

	if len(violations) > 0 {
		sort.Strings(violations)
		return errors.New(strings.Join(violations, "\n"))
	}

	fmt.Printf("import boundary checks passed for %d packages\n", len(pkgs))
	return nil
}

func listPackages(ctx context.Context, withDeps bool) ([]goListPackage, error) {
	return listPackagesInDir(ctx, mustRepoRoot(), withDeps)
}

func listPackagesInDir(ctx context.Context, directory string, withDeps bool) ([]goListPackage, error) {
	args := []string{"list", "-e", "-json"}
	if withDeps {
		args = append(args, "-deps")
	}
	args = append(args, "./...")

	output, err := execCommandInDir(ctx, directory, "go", args...)
	if err != nil {
		return nil, err
	}

	decoder := json.NewDecoder(bytes.NewReader(output))
	packages := []goListPackage{}
	for {
		var pkg goListPackage
		if err := decoder.Decode(&pkg); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return nil, err
		}
		packages = append(packages, pkg)
	}
	return packages, nil
}

func modulePathFor(pkgs []goListPackage) (string, error) {
	for _, pkg := range pkgs {
		if pkg.Module != nil && pkg.Module.Main {
			return pkg.Module.Path, nil
		}
	}
	return "", errors.New("failed to resolve main module path")
}

func readGoVersion() string {
	content, err := os.ReadFile(filepath.Join(mustRepoRoot(), "go.mod"))
	if err != nil {
		return ""
	}
	re := regexp.MustCompile(`(?m)^go\s+([0-9.]+)\s*$`)
	match := re.FindStringSubmatch(string(content))
	if len(match) == 2 {
		return match[1]
	}
	return ""
}

func readSemanticSchemaVersion() (string, error) {
	content, err := os.ReadFile(filepath.Join(mustRepoRoot(), "semantic", "semantic.go"))
	if err != nil {
		return "", err
	}
	re := regexp.MustCompile(`schemaVersion:\s*"([^"]+)"`)
	match := re.FindStringSubmatch(string(content))
	if len(match) != 2 {
		return "", errors.New("semantic schema version not found")
	}
	return match[1], nil
}

func writeJSON(path string, v any) error {
	content, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	content = append(content, '\n')
	return writeOrStdout(path, content)
}

func writeOrStdout(path string, content []byte) error {
	if path == "" {
		_, err := os.Stdout.Write(content)
		return err
	}
	return writeFile(path, content)
}

func writeFile(path string, content []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, content, 0o644)
}

func execCommand(ctx context.Context, name string, args ...string) ([]byte, error) {
	return execCommandInDir(ctx, mustRepoRoot(), name, args...)
}

func execCommandInDir(ctx context.Context, directory, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = directory
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if stderr.Len() > 0 {
			return nil, fmt.Errorf("%s %s: %w\n%s", name, strings.Join(args, " "), err, stderr.String())
		}
		return nil, fmt.Errorf("%s %s: %w", name, strings.Join(args, " "), err)
	}
	return stdout.Bytes(), nil
}

func exprString(fset *token.FileSet, expr any) string {
	var buf bytes.Buffer
	_ = printer.Fprint(&buf, fset, expr)
	return buf.String()
}

func funcSignature(fset *token.FileSet, fn *ast.FuncType) string {
	var buf bytes.Buffer
	_ = printer.Fprint(&buf, fset, fn)
	return strings.TrimPrefix(buf.String(), "func")
}

func typeDeclaration(fset *token.FileSet, spec *ast.TypeSpec) string {
	var out strings.Builder
	out.WriteString("type ")
	out.WriteString(spec.Name.Name)
	if spec.TypeParams != nil {
		out.WriteString(typeParameterList(fset, spec.TypeParams))
	}
	if spec.Assign.IsValid() {
		out.WriteString(" =")
	}
	out.WriteByte(' ')
	switch typ := spec.Type.(type) {
	case *ast.StructType:
		out.WriteString("struct { ")
		out.WriteString(strings.Join(publicStructFields(fset, typ.Fields), "; "))
		out.WriteString(" }")
	case *ast.InterfaceType:
		out.WriteString("interface { ")
		out.WriteString(strings.Join(publicInterfaceElements(fset, typ.Methods), "; "))
		out.WriteString(" }")
	default:
		out.WriteString(exprString(fset, spec.Type))
	}
	return out.String()
}

func publicStructFields(fset *token.FileSet, fields *ast.FieldList) []string {
	if fields == nil {
		return nil
	}
	out := make([]string, 0, len(fields.List))
	for _, field := range fields.List {
		names := exportedFieldNames(field.Names)
		if len(field.Names) > 0 && len(names) == 0 {
			continue
		}
		declaration := exprString(fset, field.Type)
		if len(names) > 0 {
			declaration = strings.Join(names, ", ") + " " + declaration
		}
		if field.Tag != nil {
			declaration += " " + field.Tag.Value
		}
		out = append(out, declaration)
	}
	return out
}

func publicInterfaceElements(fset *token.FileSet, fields *ast.FieldList) []string {
	if fields == nil {
		return nil
	}
	out := make([]string, 0, len(fields.List))
	for _, field := range fields.List {
		names := exportedFieldNames(field.Names)
		if len(field.Names) > 0 && len(names) == 0 {
			continue
		}
		declaration := exprString(fset, field.Type)
		if fn, ok := field.Type.(*ast.FuncType); ok {
			declaration = funcSignature(fset, fn)
		}
		if len(names) > 0 {
			declaration = strings.Join(names, ", ") + declaration
		}
		out = append(out, declaration)
	}
	return out
}

func typeParameterList(fset *token.FileSet, fields *ast.FieldList) string {
	if fields == nil || len(fields.List) == 0 {
		return ""
	}
	parameters := make([]string, 0, len(fields.List))
	for _, field := range fields.List {
		names := make([]string, 0, len(field.Names))
		for _, name := range field.Names {
			names = append(names, name.Name)
		}
		parameters = append(parameters, strings.Join(names, ", ")+" "+exprString(fset, field.Type))
	}
	return "[" + strings.Join(parameters, ", ") + "]"
}

func exportedFieldNames(names []*ast.Ident) []string {
	exported := make([]string, 0, len(names))
	for _, name := range names {
		if ast.IsExported(name.Name) {
			exported = append(exported, name.Name)
		}
	}
	return exported
}

func sortedCopy(values []string) []string {
	out := append([]string(nil), values...)
	sort.Strings(out)
	return out
}

func isStdlibImport(path string) bool {
	segment := path
	if idx := strings.Index(segment, "/"); idx >= 0 {
		segment = segment[:idx]
	}
	return !strings.Contains(segment, ".")
}

func mustRepoRoot() string {
	root, err := os.Getwd()
	if err != nil {
		panic(err)
	}
	return root
}

func runPublicApi(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("public-api", flag.ContinueOnError)
	writePath := fs.String("write", "", writeOutputHelp)
	if err := fs.Parse(args); err != nil {
		return err
	}
	pkgs, err := listPackages(ctx, false)
	if err != nil {
		return err
	}
	modulePath, err := modulePathFor(pkgs)
	if err != nil {
		return err
	}
	content, err := renderPublicAPI(modulePath, pkgs)
	if err != nil {
		return err
	}
	return writeOrStdout(*writePath, []byte(content))
}

func runDependencyInventory(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("dependency-inventory", flag.ContinueOnError)
	writePath := fs.String("write", "", writeOutputHelp)
	if err := fs.Parse(args); err != nil {
		return err
	}
	content, err := renderDependencyInventory(ctx)
	if err != nil {
		return err
	}
	return writeJSON(*writePath, content)
}

func runLicenseInventory(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("license-inventory", flag.ContinueOnError)
	writePath := fs.String("write", "", writeOutputHelp)
	if err := fs.Parse(args); err != nil {
		return err
	}
	content, err := renderLicenseInventory(ctx)
	if err != nil {
		return err
	}
	return writeJSON(*writePath, content)
}

func runTraceability(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("traceability", flag.ContinueOnError)
	writePath := fs.String("write", "", writeOutputHelp)
	atlasOutput := fs.String("atlas-output", "", "write atlas render output")
	atlasMatrixOutput := fs.String("atlas-matrix-output", "", "write atlas proof matrix")
	lopperOutput := fs.String("lopper-output", "", "write lopper render output")
	if err := fs.Parse(args); err != nil {
		return err
	}
	content, renders, err := renderTraceability(ctx)
	if err != nil {
		return err
	}
	if err := writeJSON(*writePath, content); err != nil {
		return err
	}
	if *atlasOutput != "" {
		if err := writeFile(*atlasOutput, renders["atlas"]); err != nil {
			return err
		}
	}
	if *atlasMatrixOutput != "" {
		if err := writeFile(*atlasMatrixOutput, renders["atlas-matrix"]); err != nil {
			return err
		}
	}
	if *lopperOutput != "" {
		if err := writeFile(*lopperOutput, renders["lopper"]); err != nil {
			return err
		}
	}
	return nil
}

func packagePublicAPI(pkg goListPackage, fset *token.FileSet, importer *sourceImporter) ([]string, error) {
	filesByName := make(map[string]bool, len(pkg.GoFiles))
	for _, name := range pkg.GoFiles {
		filesByName[filepath.Base(name)] = true
	}
	parsed, err := parser.ParseDir(fset, pkg.Dir, func(info os.FileInfo) bool {
		return !strings.HasSuffix(info.Name(), "_test.go") && filesByName[info.Name()]
	}, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}

	entries := []string{}
	for _, parsedPkg := range parsed {
		typeInfo := types.Info{Defs: make(map[*ast.Ident]types.Object)}
		config := types.Config{Importer: importer}
		files := make([]*ast.File, 0, len(parsedPkg.Files))
		for _, file := range parsedPkg.Files {
			files = append(files, file)
		}
		checkedPkg, err := config.Check(pkg.ImportPath, fset, files, &typeInfo)
		if err != nil {
			return nil, err
		}
		for _, file := range parsedPkg.Files {
			fileEntries, err := exportedDeclarations(fset, file, typeInfo, checkedPkg)
			if err != nil {
				return nil, err
			}
			entries = append(entries, fileEntries...)
		}
	}
	return entries, nil
}

func exportedDeclarations(fset *token.FileSet, file *ast.File, typeInfo types.Info, checkedPkg *types.Package) ([]string, error) {
	var entries []string
	for _, decl := range file.Decls {
		declEntries, err := exportedDeclaration(fset, decl, typeInfo, checkedPkg)
		if err != nil {
			return nil, err
		}
		entries = append(entries, declEntries...)
	}
	return entries, nil
}

func exportedDeclaration(fset *token.FileSet, decl ast.Decl, typeInfo types.Info, checkedPkg *types.Package) ([]string, error) {
	switch d := decl.(type) {
	case *ast.GenDecl:
		return exportedGeneralDeclaration(fset, d, typeInfo, checkedPkg)
	case *ast.FuncDecl:
		if d.Name == nil || !ast.IsExported(d.Name.Name) {
			return nil, nil
		}
		signature := funcSignature(fset, d.Type)
		if d.Recv == nil || len(d.Recv.List) == 0 {
			return []string{fmt.Sprintf("func %s%s", d.Name.Name, signature)}, nil
		}
		receiver := exprString(fset, d.Recv.List[0].Type)
		return []string{fmt.Sprintf("method (%s) %s%s", receiver, d.Name.Name, signature)}, nil
	default:
		return nil, nil
	}
}

func exportedGeneralDeclaration(fset *token.FileSet, decl *ast.GenDecl, typeInfo types.Info, checkedPkg *types.Package) ([]string, error) {
	var entries []string
	switch decl.Tok {
	case token.CONST, token.VAR:
		return exportedValueSpecs(decl, typeInfo, checkedPkg)
	case token.TYPE:
		for _, spec := range decl.Specs {
			typeSpec, ok := spec.(*ast.TypeSpec)
			if ok && ast.IsExported(typeSpec.Name.Name) {
				entries = append(entries, typeDeclaration(fset, typeSpec))
			}
		}
	}
	return entries, nil
}

func exportedValues(label string, spec *ast.ValueSpec, typeInfo types.Info, checkedPkg *types.Package) ([]string, error) {
	var entries []string
	for _, name := range spec.Names {
		if !ast.IsExported(name.Name) {
			continue
		}
		entry, err := publicValueDeclaration(label, name.Name, typeInfo.Defs[name], types.RelativeTo(checkedPkg))
		if err != nil {
			return nil, err
		}
		entries = append(entries, entry)
	}
	return entries, nil
}

func importViolations(packagePath, imp, modulePath string, knownPackages map[string]bool) []string {
	var violations []string
	if isStdlibImport(imp) {
		return violations
	}
	if !strings.HasPrefix(imp, modulePath) {
		violations = append(violations, fmt.Sprintf("%s imports external package %s", packagePath, imp))
		return violations
	}
	if !knownPackages[imp] {
		violations = append(violations, fmt.Sprintf("%s imports missing in-module package %s", packagePath, imp))
	}
	if strings.HasPrefix(imp, modulePath+"/cmd/") {
		violations = append(violations, fmt.Sprintf("%s imports command package %s", packagePath, imp))
	}
	if strings.HasPrefix(imp, modulePath+scriptsPath) && !strings.HasPrefix(packagePath, modulePath+scriptsPath) {
		violations = append(violations, fmt.Sprintf("%s imports tooling package %s", packagePath, imp))
	}
	if strings.HasPrefix(packagePath, modulePath+"/schema/") && strings.HasPrefix(imp, modulePath+"/") && !strings.HasPrefix(imp, modulePath+"/schema/") {
		violations = append(violations, fmt.Sprintf("%s must stay schema-only but imports %s", packagePath, imp))
	}
	return violations
}

func exportedValueSpecs(decl *ast.GenDecl, typeInfo types.Info, checkedPkg *types.Package) ([]string, error) {
	var entries []string
	label := "var"
	if decl.Tok == token.CONST {
		label = "const"
	}
	for _, spec := range decl.Specs {
		valueSpec, ok := spec.(*ast.ValueSpec)
		if !ok {
			continue
		}
		values, err := exportedValues(label, valueSpec, typeInfo, checkedPkg)
		if err != nil {
			return nil, err
		}
		entries = append(entries, values...)
	}
	return entries, nil
}
