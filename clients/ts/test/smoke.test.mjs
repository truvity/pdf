// Compiles (the test runs after `tsc`) and describes the service: eight unary methods.
import assert from "node:assert/strict";
import { test } from "node:test";
import { PdfService, createPdfClient } from "../dist/index.js";

const methods = ["CreateInput", "Render", "RenderInline", "Convert", "Merge", "FillForm", "Thumbnail", "Inspect"];

test("the service descriptor has the 8 methods", () => {
  assert.equal(PdfService.typeName, "truvity.pdf.v1.PdfService");
  assert.deepEqual(PdfService.methods.map((m) => m.name), methods);
  for (const m of PdfService.methods) assert.equal(m.methodKind, "unary");
});

test("createPdfClient has a function per method", () => {
  const client = createPdfClient({ unary() { throw new Error("unused"); }, stream() { throw new Error("unused"); } });
  for (const m of methods) assert.equal(typeof client[m[0].toLowerCase() + m.slice(1)], "function", m);
});
