# @truvity/pdf

TypeScript client for the PDF service (Connect over HTTP/1.1), generated from
the service's proto with protoc-gen-es and used with Connect-ES v2.

See the [repository README](https://github.com/truvity/pdf#clients) for how to
install it (the package is on GitHub Packages for now and needs a token with
`read:packages`) and for the API.

```ts
import { create } from "@bufbuild/protobuf";
import { createConnectTransport } from "@connectrpc/connect-node";
import { createPdfClient, RenderInlineRequestSchema } from "@truvity/pdf";

const pdf = createPdfClient(
  createConnectTransport({ baseUrl: "http://127.0.0.1:8080", httpVersion: "1.1" }),
);
const { output } = await pdf.renderInline(
  create(RenderInlineRequestSchema, { bundle: new TextEncoder().encode("<h1>Hello</h1>") }),
);
// output.downloadUrl is a pre-signed GET of the PDF.
```
