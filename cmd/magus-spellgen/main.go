package main

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	spellgen "github.com/egladman/magus/internal/generate/spells"
	"github.com/egladman/magus/libs/gopherbuzz/buzzgen"
	"github.com/egladman/magus/spells"
	"github.com/egladman/magus/spells/json"
	"github.com/egladman/magus/spells/toml"
	"github.com/egladman/magus/spells/yaml"
)

func main() {
	for _, language := range []spells.Language{json.Language(), toml.Language(), yaml.Language()} {
		if err := generate(language); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}
	if err := catalog(os.DirFS("spells")); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func generate(language spells.Language) error {
	name := language.Name
	body, err := buzzgen.Literal(language, 4)
	if err != nil {
		return fmt.Errorf("render %s: %w", name, err)
	}
	source := fmt.Sprintf(`namespace %s;

import "magus/spell";

export fun mgs_getName() > str { return %q; }

export fun mgs_getLanguage() > Language {
    return %s;
}
`, name, name, body)
	dir := filepath.Join("spells", name, "gen")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, name+".buzz"), []byte(source), 0o644)
}

func catalog(root fs.FS) error {
	source, err := spellgen.Catalog(root)
	if err != nil {
		return err
	}
	dir := filepath.Join("spells", "gen", "catalog")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "catalog.go"), source, 0o644)
}
