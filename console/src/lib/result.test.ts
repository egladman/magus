// result.test.ts - the generated Result type narrows the way callers rely on. The type-level cases
// fail tsc (the lint gate over tsconfig.test.json) when the shape loosens, not at run time.

import assert from "node:assert/strict";
import { test } from "node:test";
import {
  attempt,
  type Diagnostic,
  fail,
  fromPromise,
  MagusError,
  ok,
  parseJSON,
  type Result,
} from "../gen/magus/types";
import { rejected } from "./rejected";

// tsc narrows on error only once E is concrete; code generic over E checks value too.
function generic<T, E extends Error>(r: Result<T, E>): T | E | undefined {
  if (r.error) {
    return r.error satisfies E;
  }
  // @ts-expect-error value stays T | undefined while E is unresolved
  return r.value satisfies T;
}

// @ts-expect-error the error side must be an Error
type NotAnError = Result<number, string>;
export type { NotAnError };

test("checking error narrows a custom Error subclass on both sides", () => {
  const custom: Result<number, TypeError> = fail(new TypeError("bad"));
  if (custom.error) {
    custom.error satisfies TypeError;
  } else {
    custom.value satisfies number;
    assert.fail("a failed result has no value");
  }
});

test("checking error narrows the default error to a Diagnostic", () => {
  const fallback: Result<number> = ok(1);
  if (fallback.error) {
    fallback.error.code satisfies string;
    fallback.error satisfies Diagnostic;
    assert.fail("an ok result has no error");
  } else {
    fallback.value satisfies number;
    assert.equal(fallback.value, 1);
  }
});

test("T = undefined still narrows on error", () => {
  const nothing: Result<undefined> = ok(undefined);
  if (nothing.error) {
    nothing.error satisfies MagusError;
    assert.fail("an ok result has no error");
  } else {
    nothing.value satisfies undefined;
    assert.equal(nothing.value, undefined);
  }
});

test("code generic over E reads value as T | undefined", () => {
  assert.equal(generic<number, Error>(ok(3)), 3);
  const e = new Error("x");
  assert.equal(generic<number, Error>(fail(e)), e);
});

test("attempt returns the value, or a MagusError for what threw", () => {
  assert.deepEqual(
    attempt(() => 1),
    ok(1),
  );
  const r = attempt(() => JSON.parse("{"));
  assert.ok(r.error instanceof MagusError);
  assert.equal(r.error.cause instanceof SyntaxError, true);
});

test("fromPromise returns the resolved value, or a MagusError for the rejection", async () => {
  assert.deepEqual(await fromPromise(Promise.resolve("v")), ok("v"));
  const r = await fromPromise(rejected(new Error("no")));
  assert.ok(r.error instanceof MagusError);
  assert.equal(r.error.message, "no");
});

test("parseJSON parses, and reports bad text as a MagusError", () => {
  assert.deepEqual(parseJSON('{"a":1}'), ok({ a: 1 }));
  assert.ok(parseJSON("{").error instanceof MagusError);
});
