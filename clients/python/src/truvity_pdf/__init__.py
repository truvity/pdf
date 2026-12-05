"""Python client for the PDF service (Connect over HTTP/1.1).

``pdf_pb2`` holds the protobuf messages, ``PdfClient`` and ``AsyncPdfClient``
the calls.
"""

from importlib import metadata as _metadata

from .client import METHODS, SERVICE, AsyncPdfClient, ConnectError, PdfClient
from .gen.truvity.pdf.v1 import pdf_pb2

try:
    __version__ = _metadata.version("truvity-pdf")
except _metadata.PackageNotFoundError:  # running from a source checkout
    __version__ = "0.0.0"

__all__ = ["METHODS", "SERVICE", "AsyncPdfClient", "ConnectError", "PdfClient", "pdf_pb2", "__version__"]
