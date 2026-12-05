"""The package imports, its service descriptor has the 8 methods, and the
client speaks the Connect unary protocol (against a mock transport)."""

import httpx
import pytest

from truvity_pdf import METHODS, SERVICE, AsyncPdfClient, ConnectError, PdfClient, pdf_pb2


def test_service_descriptor_has_8_methods():
    service = pdf_pb2.DESCRIPTOR.services_by_name["PdfService"]
    assert service.full_name == SERVICE
    names = [m.name for m in service.methods]
    assert names == ["CreateInput", "Render", "RenderInline", "Convert", "Merge", "FillForm", "Thumbnail", "Inspect"]
    assert names == [m[0] for m in METHODS]


def test_every_method_is_on_both_clients():
    for _, py, req, resp in METHODS:
        assert callable(getattr(PdfClient, py)), py
        assert callable(getattr(AsyncPdfClient, py)), py
        assert req.DESCRIPTOR.name.endswith("Request") and resp.DESCRIPTOR.name.endswith("Response")


def _client(handler, **kw):
    return PdfClient("http://pdf.test/", client=httpx.Client(transport=httpx.MockTransport(handler)), **kw)


def test_unary_call_is_one_post_of_the_message():
    seen = {}

    def handler(req: httpx.Request) -> httpx.Response:
        seen["url"], seen["type"], seen["version"] = str(req.url), req.headers["content-type"], req.headers["connect-protocol-version"]
        msg = pdf_pb2.InspectRequest()
        msg.ParseFromString(req.content)
        seen["sha"] = msg.input_sha256
        return httpx.Response(200, content=pdf_pb2.InspectResponse(page_count=3).SerializeToString(), headers={"content-type": "application/proto"})

    resp = _client(handler).inspect(pdf_pb2.InspectRequest(input_sha256="ab" * 32))
    assert resp.page_count == 3
    assert seen == {
        "url": "http://pdf.test/truvity.pdf.v1.PdfService/Inspect",
        "type": "application/proto",
        "version": "1",
        "sha": "ab" * 32,
    }


def test_json_codec():
    def handler(req: httpx.Request) -> httpx.Response:
        assert req.headers["content-type"] == "application/json"
        assert b'"inputSha256"' in req.content
        return httpx.Response(200, json={"pageCount": 2, "encrypted": True})

    resp = _client(handler, json_codec=True).inspect(pdf_pb2.InspectRequest(input_sha256="x"))
    assert (resp.page_count, resp.encrypted) == (2, True)


def test_error_is_a_connect_error():
    def handler(req: httpx.Request) -> httpx.Response:
        return httpx.Response(400, json={"code": "invalid_argument", "message": "bad hash"}, headers={"Pdf-Error-Code": "InvalidInput"})

    with pytest.raises(ConnectError) as e:
        _client(handler).inspect(pdf_pb2.InspectRequest(input_sha256="x"))
    assert (e.value.code, e.value.message, e.value.status, e.value.service_code) == ("invalid_argument", "bad hash", 400, "InvalidInput")


def test_error_from_a_gateway_without_a_connect_body():
    with pytest.raises(ConnectError) as e:
        _client(lambda req: httpx.Response(503, text="busy")).inspect(pdf_pb2.InspectRequest())
    assert (e.value.code, e.value.status) == ("unavailable", 503)
