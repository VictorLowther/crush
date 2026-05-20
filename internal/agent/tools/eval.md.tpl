Execute JavaScript code in a sandboxed ES5.1 VM. The VM persists state across calls within the same session — variables, functions, and objects defined in one call are available in subsequent calls. Pass `reset: true` to clear all state.

Use this tool for **all arithmetic and math calculations** instead of computing numbers mentally. It provides exact results for addition, subtraction, multiplication, division, percentages, unit conversions, date/time arithmetic, and any other numeric computation — eliminating hallucination on numbers.

<instruction>
- Code must be synchronous (no async/await, no Promises).
- No file system, network, or OS access beyond the injected helpers below.
- The last expression's value is returned as the result. Use `console.log()` for intermediate output.
- Console output exceeding ~64KB will be written to an artifact file; use `view` on that path to read the full log.
</instruction>

<timeout>
Pass a `timeout` parameter (1-300 seconds, default {{ .DefaultTimeout }}) to control per-call execution time. Values are clamped to a maximum of {{ .MaxTimeout }} seconds to prevent hanging from infinite loops.
</timeout>

<helpers>
Available globals beyond standard ES5.1:

- `console.log(...)` — print to output (alias: `print(...)`)
- `read(path, {offset?, limit?})` — read a file as text. File paths are resolved relative to the working directory. `offset` and `limit` specify 1-indexed line ranges.
- `env(key?)` — get environment variable by name; with no args returns all env vars as an object.

Standard ES5.1 globals like `eval()` are also available. Combined with `read()`, this lets you load and execute JavaScript files dynamically — for example, `eval(read("script.js"))`.
</helpers>

<example>
// Arithmetic: exact calculations for any math expression
(2450 * 1.08) + 50          // 3146 total with tax and tip
(3.5 * 2.2) / 0.7           // unit conversion

// Read JSON, filter, and compute stats
const data = JSON.parse(read("data.json"));
const active = data.filter(item => item.active);
console.log(`Found ${active.length} active items`);
active.map(item => item.name)

// Load and execute a JavaScript file
eval(read("helpers.js"))
</example>
