# truvity-pdf

Python client for the PDF service (Connect over HTTP/1.1): the protobuf
messages generated from the service's proto, and a small client built on
`httpx`. Unary calls only, which is all the service has.

See the [repository README](https://github.com/truvity/pdf#clients) for how to
install it (a wheel attached to each GitHub release; no token needed) and for
the API.

```python
from truvity_pdf import PdfClient, pdf_pb2

with PdfClient("http://127.0.0.1:8080") as pdf:
    out = pdf.render_inline(pdf_pb2.RenderInlineRequest(bundle=b"<h1>Hello</h1>")).output
    # out.download_url is a pre-signed GET of the PDF.
```

Behind IAM-authenticated API Gateway, pass your own `httpx.Client` with a
SigV4 auth hook; the client signs nothing itself.
