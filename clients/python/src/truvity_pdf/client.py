"""A small Connect client for the PDF service: unary calls over HTTP/1.1.

The Connect protocol for a unary call is one POST of the request message to
``{base_url}/truvity.pdf.v1.PdfService/{Method}``. The body is the protobuf
binary encoding (``application/proto``) or JSON (``application/json``); a
failure is an HTTP error status with a JSON body ``{"code", "message"}``.
"""

from __future__ import annotations

import json
from typing import Any, TypeVar

import httpx
from google.protobuf import json_format
from google.protobuf.message import Message

from .gen.truvity.pdf.v1 import pdf_pb2

SERVICE = "truvity.pdf.v1.PdfService"

# The Connect error code of an HTTP status, for the case where the server's
# body is not a Connect error (a gateway in front of it, for example).
_CODE_OF_STATUS = {
    400: "invalid_argument",
    401: "unauthenticated",
    403: "permission_denied",
    404: "unimplemented",
    409: "aborted",
    412: "failed_precondition",
    413: "resource_exhausted",
    429: "unavailable",
    499: "canceled",
    500: "internal",
    501: "unimplemented",
    502: "unavailable",
    503: "unavailable",
    504: "unavailable",
}

_M = TypeVar("_M", bound=Message)


class ConnectError(Exception):
    """A call failed.

    ``code`` is the Connect code (``invalid_argument``, ``not_found``,
    ``deadline_exceeded``, ...), ``status`` the HTTP status, ``headers`` the
    response headers. ``service_code`` is the service's own error code (the
    ``Pdf-Error-Code`` header: ``InvalidInput``, ``Timeout``, ...) when set.
    """

    def __init__(self, code: str, message: str, status: int, headers: httpx.Headers | None = None) -> None:
        super().__init__(f"{code}: {message}" if message else code)
        self.code = code
        self.message = message
        self.status = status
        self.headers = headers if headers is not None else httpx.Headers()

    @property
    def service_code(self) -> str | None:
        return self.headers.get("Pdf-Error-Code")


def _error(resp: httpx.Response) -> ConnectError:
    code, message = _CODE_OF_STATUS.get(resp.status_code, "unknown"), resp.reason_phrase
    try:
        body = json.loads(resp.content)
        if isinstance(body, dict):
            code = body.get("code") or code
            message = body.get("message") or ""
    except ValueError:
        pass
    return ConnectError(code, message, resp.status_code, resp.headers)


class _Codec:
    def __init__(self, json_codec: bool) -> None:
        self.json = json_codec
        self.content_type = "application/json" if json_codec else "application/proto"

    def encode(self, msg: Message) -> bytes:
        if self.json:
            return json_format.MessageToJson(msg, indent=None).encode()
        return msg.SerializeToString()

    def decode(self, data: bytes, cls: type[_M]) -> _M:
        msg = cls()
        if self.json:
            json_format.Parse(data, msg, ignore_unknown_fields=True)
        else:
            msg.ParseFromString(data)
        return msg


def _request_headers(codec: _Codec, headers: dict[str, str] | None, timeout: float | None) -> dict[str, str]:
    h = {
        "Content-Type": codec.content_type,
        "Accept": codec.content_type,
        "Connect-Protocol-Version": "1",
    }
    if timeout is not None:
        h["Connect-Timeout-Ms"] = str(int(timeout * 1000))
    if headers:
        h.update(headers)
    return h


# (method name, python name, request type, response type)
METHODS: tuple[tuple[str, str, type[Message], type[Message]], ...] = (
    ("CreateInput", "create_input", pdf_pb2.CreateInputRequest, pdf_pb2.CreateInputResponse),
    ("Render", "render", pdf_pb2.RenderRequest, pdf_pb2.RenderResponse),
    ("RenderInline", "render_inline", pdf_pb2.RenderInlineRequest, pdf_pb2.RenderInlineResponse),
    ("Convert", "convert", pdf_pb2.ConvertRequest, pdf_pb2.ConvertResponse),
    ("Merge", "merge", pdf_pb2.MergeRequest, pdf_pb2.MergeResponse),
    ("FillForm", "fill_form", pdf_pb2.FillFormRequest, pdf_pb2.FillFormResponse),
    ("Thumbnail", "thumbnail", pdf_pb2.ThumbnailRequest, pdf_pb2.ThumbnailResponse),
    ("Inspect", "inspect", pdf_pb2.InspectRequest, pdf_pb2.InspectResponse),
)


class PdfClient:
    """Synchronous client of PdfService.

    ``base_url`` is the service's origin (and path prefix, if any). Pass your
    own ``httpx.Client`` for proxies, TLS settings or request signing (for a
    deployment behind IAM-authenticated API Gateway); it is then not closed by
    ``close()``. ``timeout`` is a default per call, in seconds, also sent to
    the server as ``Connect-Timeout-Ms``. ``json_codec=True`` speaks JSON
    instead of binary protobuf.
    """

    def __init__(
        self,
        base_url: str,
        *,
        client: httpx.Client | None = None,
        headers: dict[str, str] | None = None,
        timeout: float | None = 120.0,
        json_codec: bool = False,
    ) -> None:
        self._base = base_url.rstrip("/")
        self._owns = client is None
        self._http = client if client is not None else httpx.Client()
        self._headers = headers
        self._timeout = timeout
        self._codec = _Codec(json_codec)

    def __enter__(self) -> PdfClient:
        return self

    def __exit__(self, *exc: object) -> None:
        self.close()

    def close(self) -> None:
        if self._owns:
            self._http.close()

    def _call(self, method: str, request: Message, response_cls: type[_M], headers: dict[str, str] | None, timeout: float | None) -> _M:
        t = self._timeout if timeout is None else timeout
        h = {**(self._headers or {}), **(headers or {})}
        resp = self._http.post(
            f"{self._base}/{SERVICE}/{method}",
            content=self._codec.encode(request),
            headers=_request_headers(self._codec, h, t),
            timeout=t,
        )
        if resp.status_code != 200:
            raise _error(resp)
        return self._codec.decode(resp.content, response_cls)

    def create_input(self, request: pdf_pb2.CreateInputRequest, *, headers: dict[str, str] | None = None, timeout: float | None = None) -> pdf_pb2.CreateInputResponse:
        """Register an input and learn how to upload it."""
        return self._call("CreateInput", request, pdf_pb2.CreateInputResponse, headers, timeout)

    def render(self, request: pdf_pb2.RenderRequest, *, headers: dict[str, str] | None = None, timeout: float | None = None) -> pdf_pb2.RenderResponse:
        """Print an uploaded HTML document or zip bundle to PDF."""
        return self._call("Render", request, pdf_pb2.RenderResponse, headers, timeout)

    def render_inline(self, request: pdf_pb2.RenderInlineRequest, *, headers: dict[str, str] | None = None, timeout: float | None = None) -> pdf_pb2.RenderInlineResponse:
        """Render a small bundle sent in the request itself."""
        return self._call("RenderInline", request, pdf_pb2.RenderInlineResponse, headers, timeout)

    def convert(self, request: pdf_pb2.ConvertRequest, *, headers: dict[str, str] | None = None, timeout: float | None = None) -> pdf_pb2.ConvertResponse:
        """Turn an image into a one-page PDF, or resize a PDF."""
        return self._call("Convert", request, pdf_pb2.ConvertResponse, headers, timeout)

    def merge(self, request: pdf_pb2.MergeRequest, *, headers: dict[str, str] | None = None, timeout: float | None = None) -> pdf_pb2.MergeResponse:
        """Concatenate uploaded PDFs."""
        return self._call("Merge", request, pdf_pb2.MergeResponse, headers, timeout)

    def fill_form(self, request: pdf_pb2.FillFormRequest, *, headers: dict[str, str] | None = None, timeout: float | None = None) -> pdf_pb2.FillFormResponse:
        """Fill the AcroForm fields of an uploaded template."""
        return self._call("FillForm", request, pdf_pb2.FillFormResponse, headers, timeout)

    def thumbnail(self, request: pdf_pb2.ThumbnailRequest, *, headers: dict[str, str] | None = None, timeout: float | None = None) -> pdf_pb2.ThumbnailResponse:
        """Rasterise one page of an uploaded PDF."""
        return self._call("Thumbnail", request, pdf_pb2.ThumbnailResponse, headers, timeout)

    def inspect(self, request: pdf_pb2.InspectRequest, *, headers: dict[str, str] | None = None, timeout: float | None = None) -> pdf_pb2.InspectResponse:
        """Read the page count, sizes and form fields of an uploaded PDF."""
        return self._call("Inspect", request, pdf_pb2.InspectResponse, headers, timeout)


class AsyncPdfClient:
    """Asynchronous client of PdfService; the same methods as PdfClient, awaited."""

    def __init__(
        self,
        base_url: str,
        *,
        client: httpx.AsyncClient | None = None,
        headers: dict[str, str] | None = None,
        timeout: float | None = 120.0,
        json_codec: bool = False,
    ) -> None:
        self._base = base_url.rstrip("/")
        self._owns = client is None
        self._http = client if client is not None else httpx.AsyncClient()
        self._headers = headers
        self._timeout = timeout
        self._codec = _Codec(json_codec)

    async def __aenter__(self) -> AsyncPdfClient:
        return self

    async def __aexit__(self, *exc: object) -> None:
        await self.aclose()

    async def aclose(self) -> None:
        if self._owns:
            await self._http.aclose()

    async def _call(self, method: str, request: Message, response_cls: type[_M], headers: dict[str, str] | None, timeout: float | None) -> _M:
        t = self._timeout if timeout is None else timeout
        h = {**(self._headers or {}), **(headers or {})}
        resp = await self._http.post(
            f"{self._base}/{SERVICE}/{method}",
            content=self._codec.encode(request),
            headers=_request_headers(self._codec, h, t),
            timeout=t,
        )
        if resp.status_code != 200:
            raise _error(resp)
        return self._codec.decode(resp.content, response_cls)

    async def create_input(self, request: pdf_pb2.CreateInputRequest, *, headers: dict[str, str] | None = None, timeout: float | None = None) -> pdf_pb2.CreateInputResponse:
        return await self._call("CreateInput", request, pdf_pb2.CreateInputResponse, headers, timeout)

    async def render(self, request: pdf_pb2.RenderRequest, *, headers: dict[str, str] | None = None, timeout: float | None = None) -> pdf_pb2.RenderResponse:
        return await self._call("Render", request, pdf_pb2.RenderResponse, headers, timeout)

    async def render_inline(self, request: pdf_pb2.RenderInlineRequest, *, headers: dict[str, str] | None = None, timeout: float | None = None) -> pdf_pb2.RenderInlineResponse:
        return await self._call("RenderInline", request, pdf_pb2.RenderInlineResponse, headers, timeout)

    async def convert(self, request: pdf_pb2.ConvertRequest, *, headers: dict[str, str] | None = None, timeout: float | None = None) -> pdf_pb2.ConvertResponse:
        return await self._call("Convert", request, pdf_pb2.ConvertResponse, headers, timeout)

    async def merge(self, request: pdf_pb2.MergeRequest, *, headers: dict[str, str] | None = None, timeout: float | None = None) -> pdf_pb2.MergeResponse:
        return await self._call("Merge", request, pdf_pb2.MergeResponse, headers, timeout)

    async def fill_form(self, request: pdf_pb2.FillFormRequest, *, headers: dict[str, str] | None = None, timeout: float | None = None) -> pdf_pb2.FillFormResponse:
        return await self._call("FillForm", request, pdf_pb2.FillFormResponse, headers, timeout)

    async def thumbnail(self, request: pdf_pb2.ThumbnailRequest, *, headers: dict[str, str] | None = None, timeout: float | None = None) -> pdf_pb2.ThumbnailResponse:
        return await self._call("Thumbnail", request, pdf_pb2.ThumbnailResponse, headers, timeout)

    async def inspect(self, request: pdf_pb2.InspectRequest, *, headers: dict[str, str] | None = None, timeout: float | None = None) -> pdf_pb2.InspectResponse:
        return await self._call("Inspect", request, pdf_pb2.InspectResponse, headers, timeout)
