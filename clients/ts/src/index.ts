// Client for the PDF service: Connect over HTTP/1.1, unary calls.
//
// The messages and the PdfService descriptor are generated (src/gen). Pair
// them with a Connect-ES v2 transport:
//
//   import { createConnectTransport } from "@connectrpc/connect-node";
//   import { createPdfClient } from "@truvity/pdf";
//
//   const pdf = createPdfClient(
//     createConnectTransport({ baseUrl: "https://pdf.example.com", httpVersion: "1.1" }),
//   );
import { createClient, type Client, type Transport } from "@connectrpc/connect";
import { PdfService } from "./gen/truvity/pdf/v1/pdf_pb.js";

export * from "./gen/truvity/pdf/v1/pdf_pb.js";

/** A typed client of PdfService. */
export type PdfClient = Client<typeof PdfService>;

/** createPdfClient makes a PdfService client over a Connect-ES transport. */
export function createPdfClient(transport: Transport): PdfClient {
  return createClient(PdfService, transport);
}
