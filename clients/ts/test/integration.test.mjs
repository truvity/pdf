// Runs the client against a local pdf-server. PDF_CLIENT_ENDPOINT is its base
// URL (set by `just clients-integration`); without it the test is skipped.
import assert from "node:assert/strict";
import { createHash } from "node:crypto";
import { test } from "node:test";
import { create } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import { createConnectTransport } from "@connectrpc/connect-node";
import {
  CreateInputRequestSchema,
  InspectRequestSchema,
  RenderInlineRequestSchema,
  createPdfClient,
} from "../dist/index.js";

const endpoint = process.env.PDF_CLIENT_ENDPOINT;

test("render, download, upload and inspect", { skip: !endpoint && "PDF_CLIENT_ENDPOINT is not set" }, async () => {
  const pdf = createPdfClient(createConnectTransport({ baseUrl: endpoint, httpVersion: "1.1" }));

  const { output } = await pdf.renderInline(
    create(RenderInlineRequestSchema, { bundle: new TextEncoder().encode("<h1>Hello from the TypeScript client</h1>") }),
  );
  assert.ok(output && output.pageCount === 1);
  const doc = new Uint8Array(await (await fetch(output.downloadUrl)).arrayBuffer());
  assert.equal(new TextDecoder().decode(doc.subarray(0, 5)), "%PDF-");

  const sha256 = createHash("sha256").update(doc).digest("hex");
  const input = await pdf.createInput(
    create(CreateInputRequestSchema, { sha256, size: BigInt(doc.length), contentType: "application/pdf" }),
  );
  if (!input.exists) {
    const headers = Object.entries(input.uploadHeaders).filter(([k]) => k.toLowerCase() !== "content-length");
    const put = await fetch(input.uploadUrl, { method: "PUT", headers: Object.fromEntries(headers), body: doc });
    assert.ok(put.ok, `upload: ${put.status}`);
  }
  const info = await pdf.inspect(create(InspectRequestSchema, { inputSha256: sha256 }));
  assert.equal(info.pageCount, 1);
  assert.equal(info.encrypted, false);
});

test("a bad request is a Connect error", { skip: !endpoint && "PDF_CLIENT_ENDPOINT is not set" }, async () => {
  const pdf = createPdfClient(createConnectTransport({ baseUrl: endpoint, httpVersion: "1.1" }));
  await assert.rejects(
    pdf.inspect(create(InspectRequestSchema, { inputSha256: "not-a-hash" })),
    (err) => ConnectError.from(err).code === Code.InvalidArgument,
  );
});
