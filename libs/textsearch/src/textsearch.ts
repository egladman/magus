export interface TextSearchEntry {
  title: string;
  tags?: readonly string[];
  description?: string;
  text?: string;
}

// One ranked hit: the caller's own record (its full type preserved through the generic) and
// a relevance score.
export interface TextSearchResult<E extends TextSearchEntry> {
  entry: E;
  score: number;
}

export type Token =
  | { t: "(" | ")" | "and" | "or" | "not" }
  | {
      t: "term";
      field: string | null;
      value: string;
      phrase: boolean;
      wildcard: boolean;
      display: string;
    };

// The parsed query AST: a discriminated union over `op`.
interface TermNode {
  op: "term";
  field: string | null;
  value: string;
  phrase: boolean;
  wildcard: boolean;
}
interface NotNode {
  op: "not";
  kid: QueryNode;
}
interface GroupNode {
  op: "and" | "or";
  kids: QueryNode[];
}
type QueryNode = TermNode | NotNode | GroupNode;

function tokenize(raw: string): Token[] {
  const toks: Token[] = [];
  const fieldStack: (string | null)[] = [];
  let i = 0;
  const n = raw.length;
  const curField = (): string | null => fieldStack.at(-1) ?? null;
  const isSpace = (c: string): boolean => c === " " || c === "\t" || c === "\n" || c === "\r";
  while (i < n) {
    const c = raw.charAt(i);
    if (isSpace(c)) {
      i++;
      continue;
    }
    if (c === "(") {
      toks.push({ t: "(" });
      fieldStack.push(null);
      i++;
      continue;
    }
    if (c === ")") {
      toks.push({ t: ")" });
      if (fieldStack.length) fieldStack.pop();
      i++;
      continue;
    }
    if (c === "-" && i + 1 < n && !isSpace(raw.charAt(i + 1))) {
      toks.push({ t: "not" });
      i++;
      continue;
    }
    // Optional field: prefix (word chars then a colon).
    let field: string | null = null;
    let j = i;
    while (j < n && /[a-z0-9_.\-]/i.test(raw.charAt(j))) j++;
    if (j < n && raw.charAt(j) === ":" && j > i) {
      field = raw.slice(i, j).toLowerCase();
      i = j + 1;
      if (i < n && raw.charAt(i) === "(") {
        toks.push({ t: "(" });
        fieldStack.push(field);
        i++;
        continue;
      }
    }
    // Value: quoted or bare (stopping at whitespace/parens).
    let value: string;
    let phrase = false;
    if (i < n && raw.charAt(i) === '"') {
      let end = raw.indexOf('"', i + 1);
      if (end === -1) end = n;
      value = raw.slice(i + 1, end);
      phrase = field === null;
      i = end + 1;
    } else {
      const vs = i;
      while (i < n && !isSpace(raw.charAt(i)) && raw.charAt(i) !== "(" && raw.charAt(i) !== ")")
        i++;
      value = raw.slice(vs, i);
    }
    if (value === "" && field === null) continue;
    if (field === null && !phrase) {
      const up = value.toUpperCase();
      if (up === "AND") {
        toks.push({ t: "and" });
        continue;
      }
      if (up === "OR") {
        toks.push({ t: "or" });
        continue;
      }
      if (up === "NOT") {
        toks.push({ t: "not" });
        continue;
      }
    }
    toks.push({
      t: "term",
      field: field !== null ? field : curField(),
      value: value.toLowerCase(),
      phrase,
      wildcard: value.indexOf("*") !== -1,
      display: value,
    });
  }
  return toks;
}

// Recursive-descent parse into an AST. Precedence: NOT > AND (implicit or explicit) > OR.
function parse(toks: Token[]): QueryNode | null {
  let pos = 0;
  const peek = (): Token | undefined => toks[pos];
  function parseOr(): QueryNode | null {
    const kids = [parseAnd()];
    let tk: Token | undefined;
    while ((tk = peek()) && tk.t === "or") {
      pos++;
      kids.push(parseAnd());
    }
    const k = kids.filter((x): x is QueryNode => x !== null);
    return k.length > 1 ? { op: "or", kids: k } : (k[0] ?? null);
  }
  function parseAnd(): QueryNode | null {
    const kids = [parseNot()];
    let tk: Token | undefined;
    while ((tk = peek()) && tk.t !== "or" && tk.t !== ")") {
      if (tk.t === "and") {
        pos++;
        const next = peek();
        if (!next || next.t === "or" || next.t === ")") break;
      }
      kids.push(parseNot());
    }
    const k = kids.filter((x): x is QueryNode => x !== null);
    return k.length > 1 ? { op: "and", kids: k } : (k[0] ?? null);
  }
  // Counted, not recursed. A search box is a paste target, and a run of tens of thousands
  // of "-" characters is one stack frame per token here and another per node in evalNode.
  // Double negation cancels, so the run's parity is the whole of what it means and the
  // depth never grows past one.
  function parseNot(): QueryNode | null {
    let negations = 0;
    let tk: Token | undefined;
    while ((tk = peek()) && tk.t === "not") {
      pos++;
      negations++;
    }
    const k = parsePrimary();
    if (!k) return null;
    return negations % 2 ? { op: "not", kid: k } : k;
  }
  // Looped for the reason parseNot is counted: skipping a stray token was a tail call, so
  // a pasted run of ")" recursed once per character.
  function parsePrimary(): QueryNode | null {
    for (;;) {
      const tk = peek();
      if (!tk) return null;
      if (tk.t === "(") {
        pos++;
        const inner = parseOr();
        const close = peek();
        if (close && close.t === ")") pos++;
        return inner;
      }
      if (tk.t === "term") {
        pos++;
        return {
          op: "term",
          field: tk.field,
          value: tk.value,
          phrase: tk.phrase,
          wildcard: tk.wildcard,
        };
      }
      pos++; // stray ) / operator - skip and continue
    }
  }
  return parseOr();
}

// The raw token stream for a query. Exported so a consumer can render a chip preview (the
// fields, phrases, brackets, and connectives the user typed) without re-implementing the lexer.
// The parsed AST stays module-internal - no consumer reads it - so it never leaks the private
// QueryNode type through the public API.
export function buildQuery(raw: string): Token[] {
  return tokenize(raw);
}

// Positive (non-negated) leaf values, for snippet/title highlighting.
export function getPositiveTerms(raw: string): string[] {
  const collect = (node: QueryNode | null, neg: boolean, acc: string[]): string[] => {
    if (!node) return acc;
    if (node.op === "term") {
      if (!neg && node.value) acc.push(node.value);
      return acc;
    }
    if (node.op === "not") return collect(node.kid, !neg, acc);
    node.kids.forEach((k) => {
      collect(k, neg, acc);
    });
    return acc;
  };
  return collect(parse(tokenize(raw)), false, []);
}

// One interpreted piece of a query, for the "how this parsed" preview: the scope (a field or
// free text), the value, and whether it is negated / a phrase / a wildcard.
export interface QueryPart {
  field: string | null;
  value: string;
  neg: boolean;
  phrase: boolean;
  wildcard: boolean;
}

// describeQuery walks the parsed AST and returns the interpreted parts in order, so a UI can
// show a user how their typed query was understood (field scoping, exclusions, phrases,
// wildcards). Returns [] for an empty/unparsable query. Reached through the createTextSearch
// factory (describeQuery method), not imported directly by any consumer.
function describeQuery(raw: string): QueryPart[] {
  const parts: QueryPart[] = [];
  const walk = (node: QueryNode | null, neg: boolean): void => {
    if (!node) return;
    if (node.op === "term") {
      parts.push({
        field: node.field,
        value: node.value,
        neg,
        phrase: node.phrase,
        wildcard: node.wildcard,
      });
      return;
    }
    if (node.op === "not") {
      walk(node.kid, !neg);
      return;
    }
    node.kids.forEach((k) => walk(k, neg));
  };
  walk(parse(tokenize(raw)), false);
  return parts;
}

type PackedHits = { value: Uint8Array; error?: undefined } | { error: string; value?: undefined };

interface SearchRuntime {
  search(rows: readonly TextSearchEntry[], query: string): PackedHits;
}

type SearchResult<E extends TextSearchEntry> =
  | { value: TextSearchResult<E>[]; error?: undefined }
  | { error: string; value?: undefined };

export function runSearch<E extends TextSearchEntry>(
  index: readonly E[],
  query: string,
): SearchResult<E> {
  const runtime = (globalThis as { buzz?: SearchRuntime }).buzz;
  if (typeof runtime?.search !== "function") return { error: "Search runtime unavailable." };
  const result = runtime.search(index, query);
  if (result.error !== undefined) return { error: result.error };
  const bytes = result.value;
  if (!(bytes instanceof Uint8Array) || bytes.byteLength % 8 !== 0) {
    return { error: "Invalid search response." };
  }
  const view = new DataView(bytes.buffer, bytes.byteOffset, bytes.byteLength);
  const value: TextSearchResult<E>[] = [];
  for (let i = 0; i < view.byteLength; i += 8) {
    const entry = index[view.getUint32(i, true)];
    if (!entry) return { error: "Invalid search result index." };
    value.push({ entry, score: view.getUint32(i + 4, true) });
  }
  return { value };
}

function buildSnippet(text: string, terms: string[], windowChars = 150): string {
  if (!text) return "";
  const low = text.toLowerCase();
  let pos = -1;
  for (const term of terms) {
    const p = low.indexOf(term);
    if (p !== -1 && (pos === -1 || p < pos)) pos = p;
  }
  let start = pos === -1 ? 0 : Math.max(0, pos - 50);
  if (start > 0) {
    const sp = text.indexOf(" ", start);
    if (sp !== -1 && sp - start < 20) start = sp + 1;
  }
  return (
    (start > 0 ? "..." : "") +
    text.slice(start, start + windowChars) +
    (start + windowChars < text.length ? "..." : "")
  );
}

export type TextSearchSource<E extends TextSearchEntry> =
  | readonly E[]
  | ((signal?: AbortSignal) => readonly E[] | null | Promise<readonly E[] | null>);

export interface TextSearcher<E extends TextSearchEntry> {
  load(signal?: AbortSignal): Promise<readonly E[] | null>;
  isReady(): boolean;
  entries(): readonly E[] | null;
  runSearch(query: string): SearchResult<E> | null;
  getPositiveTerms(query: string): string[];
  describeQuery(query: string): QueryPart[];
  buildSnippet(text: string, terms: string[], windowChars?: number): string;
}

export function createTextSearch<E extends TextSearchEntry>(
  source: TextSearchSource<E>,
): TextSearcher<E> {
  const loader = typeof source === "function" ? source : null;
  let cached: readonly E[] | null = typeof source === "function" ? null : source;
  let inflight: Promise<readonly E[] | null> | null = null;

  const load = (signal?: AbortSignal): Promise<readonly E[] | null> => {
    // Null tests rather than truthiness throughout: an empty array is a LOADED index of
    // zero records, and the two read the same under `if (cached)` only by accident of
    // arrays being truthy. Saying which one is meant is what keeps the distinction from
    // inverting under a later edit.
    if (cached !== null) return Promise.resolve(cached);
    if (!loader) return Promise.resolve(null);
    if (inflight) return inflight;
    const p = Promise.resolve(loader(signal)).then((data) => {
      if (data != null) cached = data;
      return data;
    });
    // Clear inflight once the load settles, whether it fulfilled or yielded null.
    // A null load leaves `cached` null, so isReady() stays false and the next
    // load() re-runs the loader rather than replaying the same failed promise forever.
    inflight = p.finally(() => {
      inflight = null;
    });
    return inflight;
  };

  return {
    load,
    isReady: () => cached !== null,
    entries: () => cached,
    runSearch: (query) => (cached !== null ? runSearch(cached, query) : null),
    getPositiveTerms: (query) => getPositiveTerms(query),
    describeQuery: (query) => describeQuery(query),
    buildSnippet: (text, terms, windowChars) => buildSnippet(text, terms, windowChars),
  };
}
