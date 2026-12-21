package laravel

import (
	"errors"
	"fmt"

	"github.com/stubbedev/phpkit/ast"
	"github.com/stubbedev/phpkit/consteval"
	"github.com/stubbedev/phpkit/names"
	"github.com/stubbedev/phpkit/parser"
	"github.com/stubbedev/phpkit/phpfile"
	"github.com/stubbedev/phpkit/token"
)

const projectPHP = token.Latest

var (
	errPHPSyntax        = errors.New("syntax error")
	errConfigNoReturn   = errors.New("has no return statement")
	errConfigNotAnArray = errors.New("does not return an array")
)

func prepareProgram(path string, src []byte) (*consteval.Program, error) {
	text := string(src)

	tree, err := parser.Parse(text, projectPHP)
	if err != nil {
		return nil, fmt.Errorf("parse %w", parser.FileError(path, err))
	}

	err = syntaxError(path, tree)
	if err != nil {
		return nil, errors.Join(err, tree.Close())
	}

	program := consteval.Prepare(tree, text, names.Resolve(tree, text))

	err = tree.Close()
	if err != nil {
		return nil, fmt.Errorf("release the syntax tree of %s: %w", path, err)
	}

	return program, nil
}

func syntaxError(path string, tree *ast.File) error {
	if len(tree.Errors) == 0 {
		return nil
	}

	first := tree.Errors[0]

	return fmt.Errorf("%s: %w at offset %d: %s", path, errPHPSyntax, first.Start, first.Message)
}

func parsePHP(path string, src []byte, use func(*phpfile.File) error) error {
	var useErr error

	err := phpfile.Inspect(path, string(src), func(file *phpfile.File) {
		useErr = syntaxError(path, file.Tree)
		if useErr == nil {
			useErr = use(file)
		}
	})
	if err != nil {
		return fmt.Errorf("parse %w", err)
	}

	return useErr
}

func (p *Project) runFile(path string) (consteval.Value, error) {
	program, err := loadCached(p.cache, path, func(src []byte) (*consteval.Program, error) {
		return prepareProgram(path, src)
	})
	if err != nil {
		return consteval.Value{}, err
	}

	opts := p.eval()
	opts.File = consteval.StringValue(path)

	value, returned := program.Run(opts)
	if !returned {
		return consteval.Value{}, fmt.Errorf("%s %w", path, errConfigNoReturn)
	}

	return value, nil
}
