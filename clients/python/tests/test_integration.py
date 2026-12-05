"""The client against a local pdf-server. PDF_CLIENT_ENDPOINT is its base URL
(set by `just clients-integration`); without it these tests are skipped."""

import asyncio
import hashlib
import os

import httpx
import pytest

from truvity_pdf import AsyncPdfClient, ConnectError, PdfClient, pdf_pb2

ENDPOINT = os.environ.get("PDF_CLIENT_ENDPOINT")
pytestmark = pytest.mark.skipif(not ENDPOINT, reason="PDF_CLIENT_ENDPOINT is not set")

HTML = b"<h1>Hello from the Python client</h1>"


def upload(pdf: PdfClient, data: bytes, content_type: str) -> str:
    sha = hashlib.sha256(data).hexdigest()
    r = pdf.create_input(pdf_pb2.CreateInputRequest(sha256=sha, size=len(data), content_type=content_type))
    if not r.exists:
        headers = {k: v for k, v in r.upload_headers.items() if k.lower() != "content-length"}
        put = httpx.put(r.upload_url, content=data, headers=headers)
        assert put.is_success, put.text
    return sha


def test_render_download_upload_inspect():
    with PdfClient(ENDPOINT) as pdf:
        out = pdf.render_inline(pdf_pb2.RenderInlineRequest(bundle=HTML)).output
        assert out.page_count == 1
        doc = httpx.get(out.download_url).content
        assert doc.startswith(b"%PDF-")
        sha = upload(pdf, doc, "application/pdf")
        info = pdf.inspect(pdf_pb2.InspectRequest(input_sha256=sha))
        assert info.page_count == 1 and not info.encrypted


def test_json_codec_and_error():
    with PdfClient(ENDPOINT, json_codec=True) as pdf:
        assert pdf.render_inline(pdf_pb2.RenderInlineRequest(bundle=HTML)).output.page_count == 1
        with pytest.raises(ConnectError) as e:
            pdf.inspect(pdf_pb2.InspectRequest(input_sha256="not-a-hash"))
        assert e.value.code == "invalid_argument"


def test_async_client():
    async def go() -> int:
        async with AsyncPdfClient(ENDPOINT) as pdf:
            return (await pdf.render_inline(pdf_pb2.RenderInlineRequest(bundle=HTML))).output.page_count

    assert asyncio.run(go()) == 1
