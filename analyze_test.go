package moejs_test

import (
	"os"
	"path/filepath"
	"sort"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Yachiiiiyo/moejs"
)

func TestModuleAndScriptVerifyAndAnalyze(t *testing.T) {
	t.Run("nil_receivers", func(t *testing.T) {
		var m *moejs.Module
		var s *moejs.Script
		assert.Error(t, m.Verify())
		assert.Error(t, s.Verify())
		assert.Equal(t, moejs.ModuleAnalysis{}, m.Analyze())
		assert.Equal(t, moejs.ModuleAnalysis{}, s.Analyze())
	})

	t.Run("module_verify_and_analyze", func(t *testing.T) {
		mod, err := moejs.Compile("sample.js", `
			const secret = 1;
			export function run(x) {
				const re = /\d+/g;
				return JSON.stringify({ ok: re.test(x), n: secret });
			}
			export const meta = { name: "sample" };
		`)
		require.NoError(t, err)
		require.NoError(t, mod.Verify())

		a := mod.Analyze()
		assert.Equal(t, []string{"meta", "run"}, a.Exports)
		assert.Empty(t, a.Imports)
		assert.Equal(t, []string{"JSON"}, a.Globals)
		assert.Equal(t, []string{"JSON"}, a.GlobalsRead)
		assert.Empty(t, a.GlobalsWritten)
		assert.Equal(t, 1, a.RegExpCount)
		assert.Equal(t, 2, a.FunctionCount)
		assert.False(t, a.UsesEval)
		assert.False(t, a.UsesFunctionCtor)
		assert.False(t, a.UsesDynamicImport)
		assert.False(t, a.UsesImportMeta)
		assert.False(t, a.UsesAsync)
		assert.False(t, a.UsesGenerators)
		assert.False(t, a.UsesWith)
	})

	t.Run("linked_module_reexports", func(t *testing.T) {
		dep1, err := moejs.Compile("dep1.js", `
			export const a = 1;
			export const b = 2;
		`)
		require.NoError(t, err)
		require.NoError(t, dep1.Verify())

		dep2, err := moejs.Compile("dep2.js", `
			export const c = 3;
			export const d = 4;
		`)
		require.NoError(t, err)
		require.NoError(t, dep2.Verify())

		entry, err := moejs.Compile("entry.js", `
			export { a as alpha } from "./dep1.js";
			export * from "./dep2.js";
			export * as ns from "./dep1.js";
			export const local = 99;
		`)
		require.NoError(t, err)
		require.NoError(t, entry.Verify())

		// Unlinked Analyze reports only local exports.
		unlinked := entry.Analyze()
		assert.Equal(t, []string{"local"}, unlinked.Exports)
		assert.Equal(t, []string{"./dep1.js", "./dep2.js"}, unlinked.Imports)

		linked, err := moejs.Link(entry, func(_ moejs.Referrer, spec string) (*moejs.Module, error) {
			switch spec {
			case "./dep1.js":
				return dep1, nil
			case "./dep2.js":
				return dep2, nil
			}
			return nil, os.ErrNotExist
		})
		require.NoError(t, err)
		require.NoError(t, linked.Verify())

		// Linked Analyze reflects all re-exports sorted.
		la := linked.Analyze()
		assert.Equal(t, []string{"alpha", "c", "d", "local", "ns"}, la.Exports)
		assert.Equal(t, []string{"./dep1.js", "./dep2.js"}, la.Imports)
	})

	t.Run("script_verify_and_analyze", func(t *testing.T) {
		sc, err := moejs.CompileScript("s.js", `
			function helper(o) {
				with (o) {
					out = val + 1;
				}
			}
			helper({ val: 1 });
			eval("1 + 1");
		`)
		require.NoError(t, err)
		require.NoError(t, sc.Verify())

		a := sc.Analyze()
		assert.Empty(t, a.Exports)
		assert.Empty(t, a.Imports)
		assert.True(t, a.UsesWith)
		assert.True(t, a.UsesEval)
		assert.Contains(t, a.GlobalsWritten, "out")
		assert.Contains(t, a.GlobalsRead, "val")
	})
}

func TestPluginCorpusVerifyAndAnalyze(t *testing.T) {
	paths, err := filepath.Glob(filepath.Join("bench", "testdata", "plugins", "*", "plugin.js"))
	require.NoError(t, err)
	if len(paths) == 0 {
		t.Skip("the new-api plugins are not fetched; run bench/testdata/plugins/fetch.sh")
	}
	sort.Strings(paths)

	for _, path := range paths {
		name := filepath.Base(filepath.Dir(path))
		t.Run(name, func(t *testing.T) {
			src, err := os.ReadFile(path)
			require.NoError(t, err)
			mod, err := moejs.Compile(path, string(src))
			require.NoError(t, err)
			require.NoError(t, mod.Verify(), "plugin %s failed bytecode verification", name)

			a := mod.Analyze()
			assert.Equal(t, mod.Exports(), a.Exports)
			assert.NotEmpty(t, a.Exports)
			assert.Positive(t, a.FunctionCount)
			assert.Positive(t, a.InstructionCount)
			assert.GreaterOrEqual(t, a.BytecodeWords, a.InstructionCount)
			assert.Positive(t, a.MaxRegs)
			assert.Positive(t, a.MaxLine)
			assert.False(t, a.UsesEval, "plugin %s unexpectedly uses eval", name)
			assert.False(t, a.UsesFunctionCtor, "plugin %s unexpectedly uses Function", name)
			assert.False(t, a.UsesDynamicImport, "plugin %s unexpectedly uses dynamic import", name)
			assert.False(t, a.UsesWith, "plugin %s unexpectedly uses with", name)
		})
	}
}
