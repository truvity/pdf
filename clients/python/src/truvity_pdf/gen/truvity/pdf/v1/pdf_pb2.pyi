from google.protobuf import timestamp_pb2 as _timestamp_pb2
from google.protobuf.internal import containers as _containers
from google.protobuf.internal import enum_type_wrapper as _enum_type_wrapper
from google.protobuf import descriptor as _descriptor
from google.protobuf import message as _message
from typing import ClassVar as _ClassVar, Iterable as _Iterable, Mapping as _Mapping, Optional as _Optional, Union as _Union

DESCRIPTOR: _descriptor.FileDescriptor

class ThumbnailFormat(int, metaclass=_enum_type_wrapper.EnumTypeWrapper):
    __slots__ = ()
    THUMBNAIL_FORMAT_UNSPECIFIED: _ClassVar[ThumbnailFormat]
    THUMBNAIL_FORMAT_PNG: _ClassVar[ThumbnailFormat]
    THUMBNAIL_FORMAT_WEBP: _ClassVar[ThumbnailFormat]

class FormFieldType(int, metaclass=_enum_type_wrapper.EnumTypeWrapper):
    __slots__ = ()
    FORM_FIELD_TYPE_UNSPECIFIED: _ClassVar[FormFieldType]
    FORM_FIELD_TYPE_TEXT: _ClassVar[FormFieldType]
    FORM_FIELD_TYPE_CHECKBOX: _ClassVar[FormFieldType]
    FORM_FIELD_TYPE_RADIO: _ClassVar[FormFieldType]
    FORM_FIELD_TYPE_COMBO: _ClassVar[FormFieldType]
    FORM_FIELD_TYPE_LIST: _ClassVar[FormFieldType]
    FORM_FIELD_TYPE_BUTTON: _ClassVar[FormFieldType]
    FORM_FIELD_TYPE_SIGNATURE: _ClassVar[FormFieldType]

class ConvertKind(int, metaclass=_enum_type_wrapper.EnumTypeWrapper):
    __slots__ = ()
    CONVERT_KIND_UNSPECIFIED: _ClassVar[ConvertKind]
    CONVERT_KIND_IMAGE_TO_PDF: _ClassVar[ConvertKind]
    CONVERT_KIND_RESIZE: _ClassVar[ConvertKind]

class ImageLayout(int, metaclass=_enum_type_wrapper.EnumTypeWrapper):
    __slots__ = ()
    IMAGE_LAYOUT_UNSPECIFIED: _ClassVar[ImageLayout]
    IMAGE_LAYOUT_FIT_PAGE: _ClassVar[ImageLayout]
    IMAGE_LAYOUT_WIDTH_FIT: _ClassVar[ImageLayout]
THUMBNAIL_FORMAT_UNSPECIFIED: ThumbnailFormat
THUMBNAIL_FORMAT_PNG: ThumbnailFormat
THUMBNAIL_FORMAT_WEBP: ThumbnailFormat
FORM_FIELD_TYPE_UNSPECIFIED: FormFieldType
FORM_FIELD_TYPE_TEXT: FormFieldType
FORM_FIELD_TYPE_CHECKBOX: FormFieldType
FORM_FIELD_TYPE_RADIO: FormFieldType
FORM_FIELD_TYPE_COMBO: FormFieldType
FORM_FIELD_TYPE_LIST: FormFieldType
FORM_FIELD_TYPE_BUTTON: FormFieldType
FORM_FIELD_TYPE_SIGNATURE: FormFieldType
CONVERT_KIND_UNSPECIFIED: ConvertKind
CONVERT_KIND_IMAGE_TO_PDF: ConvertKind
CONVERT_KIND_RESIZE: ConvertKind
IMAGE_LAYOUT_UNSPECIFIED: ImageLayout
IMAGE_LAYOUT_FIT_PAGE: ImageLayout
IMAGE_LAYOUT_WIDTH_FIT: ImageLayout

class CreateInputRequest(_message.Message):
    __slots__ = ("sha256", "size", "content_type")
    SHA256_FIELD_NUMBER: _ClassVar[int]
    SIZE_FIELD_NUMBER: _ClassVar[int]
    CONTENT_TYPE_FIELD_NUMBER: _ClassVar[int]
    sha256: str
    size: int
    content_type: str
    def __init__(self, sha256: _Optional[str] = ..., size: _Optional[int] = ..., content_type: _Optional[str] = ...) -> None: ...

class CreateInputResponse(_message.Message):
    __slots__ = ("exists", "upload_url", "upload_headers", "expires_at")
    class UploadHeadersEntry(_message.Message):
        __slots__ = ("key", "value")
        KEY_FIELD_NUMBER: _ClassVar[int]
        VALUE_FIELD_NUMBER: _ClassVar[int]
        key: str
        value: str
        def __init__(self, key: _Optional[str] = ..., value: _Optional[str] = ...) -> None: ...
    EXISTS_FIELD_NUMBER: _ClassVar[int]
    UPLOAD_URL_FIELD_NUMBER: _ClassVar[int]
    UPLOAD_HEADERS_FIELD_NUMBER: _ClassVar[int]
    EXPIRES_AT_FIELD_NUMBER: _ClassVar[int]
    exists: bool
    upload_url: str
    upload_headers: _containers.ScalarMap[str, str]
    expires_at: _timestamp_pb2.Timestamp
    def __init__(self, exists: bool = ..., upload_url: _Optional[str] = ..., upload_headers: _Optional[_Mapping[str, str]] = ..., expires_at: _Optional[_Union[_timestamp_pb2.Timestamp, _Mapping]] = ...) -> None: ...

class RenderRequest(_message.Message):
    __slots__ = ("input_sha256", "options")
    INPUT_SHA256_FIELD_NUMBER: _ClassVar[int]
    OPTIONS_FIELD_NUMBER: _ClassVar[int]
    input_sha256: str
    options: RenderOptions
    def __init__(self, input_sha256: _Optional[str] = ..., options: _Optional[_Union[RenderOptions, _Mapping]] = ...) -> None: ...

class RenderResponse(_message.Message):
    __slots__ = ("output",)
    OUTPUT_FIELD_NUMBER: _ClassVar[int]
    output: Output
    def __init__(self, output: _Optional[_Union[Output, _Mapping]] = ...) -> None: ...

class RenderInlineRequest(_message.Message):
    __slots__ = ("bundle", "options")
    BUNDLE_FIELD_NUMBER: _ClassVar[int]
    OPTIONS_FIELD_NUMBER: _ClassVar[int]
    bundle: bytes
    options: RenderOptions
    def __init__(self, bundle: _Optional[bytes] = ..., options: _Optional[_Union[RenderOptions, _Mapping]] = ...) -> None: ...

class RenderInlineResponse(_message.Message):
    __slots__ = ("output",)
    OUTPUT_FIELD_NUMBER: _ClassVar[int]
    output: Output
    def __init__(self, output: _Optional[_Union[Output, _Mapping]] = ...) -> None: ...

class ConvertRequest(_message.Message):
    __slots__ = ("input_sha256", "options")
    INPUT_SHA256_FIELD_NUMBER: _ClassVar[int]
    OPTIONS_FIELD_NUMBER: _ClassVar[int]
    input_sha256: str
    options: ConvertOptions
    def __init__(self, input_sha256: _Optional[str] = ..., options: _Optional[_Union[ConvertOptions, _Mapping]] = ...) -> None: ...

class ConvertResponse(_message.Message):
    __slots__ = ("output",)
    OUTPUT_FIELD_NUMBER: _ClassVar[int]
    output: Output
    def __init__(self, output: _Optional[_Union[Output, _Mapping]] = ...) -> None: ...

class MergeRequest(_message.Message):
    __slots__ = ("input_sha256s",)
    INPUT_SHA256S_FIELD_NUMBER: _ClassVar[int]
    input_sha256s: _containers.RepeatedScalarFieldContainer[str]
    def __init__(self, input_sha256s: _Optional[_Iterable[str]] = ...) -> None: ...

class MergeResponse(_message.Message):
    __slots__ = ("output",)
    OUTPUT_FIELD_NUMBER: _ClassVar[int]
    output: Output
    def __init__(self, output: _Optional[_Union[Output, _Mapping]] = ...) -> None: ...

class FillFormRequest(_message.Message):
    __slots__ = ("template_sha256", "fields", "flatten", "font")
    class FieldsEntry(_message.Message):
        __slots__ = ("key", "value")
        KEY_FIELD_NUMBER: _ClassVar[int]
        VALUE_FIELD_NUMBER: _ClassVar[int]
        key: str
        value: str
        def __init__(self, key: _Optional[str] = ..., value: _Optional[str] = ...) -> None: ...
    TEMPLATE_SHA256_FIELD_NUMBER: _ClassVar[int]
    FIELDS_FIELD_NUMBER: _ClassVar[int]
    FLATTEN_FIELD_NUMBER: _ClassVar[int]
    FONT_FIELD_NUMBER: _ClassVar[int]
    template_sha256: str
    fields: _containers.ScalarMap[str, str]
    flatten: bool
    font: FontOptions
    def __init__(self, template_sha256: _Optional[str] = ..., fields: _Optional[_Mapping[str, str]] = ..., flatten: bool = ..., font: _Optional[_Union[FontOptions, _Mapping]] = ...) -> None: ...

class FillFormResponse(_message.Message):
    __slots__ = ("output",)
    OUTPUT_FIELD_NUMBER: _ClassVar[int]
    output: Output
    def __init__(self, output: _Optional[_Union[Output, _Mapping]] = ...) -> None: ...

class FontOptions(_message.Message):
    __slots__ = ("replace_unmapped", "min_size")
    REPLACE_UNMAPPED_FIELD_NUMBER: _ClassVar[int]
    MIN_SIZE_FIELD_NUMBER: _ClassVar[int]
    replace_unmapped: bool
    min_size: float
    def __init__(self, replace_unmapped: bool = ..., min_size: _Optional[float] = ...) -> None: ...

class ThumbnailRequest(_message.Message):
    __slots__ = ("input_sha256", "page", "width_px", "format")
    INPUT_SHA256_FIELD_NUMBER: _ClassVar[int]
    PAGE_FIELD_NUMBER: _ClassVar[int]
    WIDTH_PX_FIELD_NUMBER: _ClassVar[int]
    FORMAT_FIELD_NUMBER: _ClassVar[int]
    input_sha256: str
    page: int
    width_px: int
    format: ThumbnailFormat
    def __init__(self, input_sha256: _Optional[str] = ..., page: _Optional[int] = ..., width_px: _Optional[int] = ..., format: _Optional[_Union[ThumbnailFormat, str]] = ...) -> None: ...

class ThumbnailResponse(_message.Message):
    __slots__ = ("output_sha256", "download_url", "expires_at", "content_type", "width_px", "height_px", "size", "page", "page_count")
    OUTPUT_SHA256_FIELD_NUMBER: _ClassVar[int]
    DOWNLOAD_URL_FIELD_NUMBER: _ClassVar[int]
    EXPIRES_AT_FIELD_NUMBER: _ClassVar[int]
    CONTENT_TYPE_FIELD_NUMBER: _ClassVar[int]
    WIDTH_PX_FIELD_NUMBER: _ClassVar[int]
    HEIGHT_PX_FIELD_NUMBER: _ClassVar[int]
    SIZE_FIELD_NUMBER: _ClassVar[int]
    PAGE_FIELD_NUMBER: _ClassVar[int]
    PAGE_COUNT_FIELD_NUMBER: _ClassVar[int]
    output_sha256: str
    download_url: str
    expires_at: _timestamp_pb2.Timestamp
    content_type: str
    width_px: int
    height_px: int
    size: int
    page: int
    page_count: int
    def __init__(self, output_sha256: _Optional[str] = ..., download_url: _Optional[str] = ..., expires_at: _Optional[_Union[_timestamp_pb2.Timestamp, _Mapping]] = ..., content_type: _Optional[str] = ..., width_px: _Optional[int] = ..., height_px: _Optional[int] = ..., size: _Optional[int] = ..., page: _Optional[int] = ..., page_count: _Optional[int] = ...) -> None: ...

class InspectRequest(_message.Message):
    __slots__ = ("input_sha256",)
    INPUT_SHA256_FIELD_NUMBER: _ClassVar[int]
    input_sha256: str
    def __init__(self, input_sha256: _Optional[str] = ...) -> None: ...

class InspectResponse(_message.Message):
    __slots__ = ("page_count", "pages", "fields", "encrypted")
    PAGE_COUNT_FIELD_NUMBER: _ClassVar[int]
    PAGES_FIELD_NUMBER: _ClassVar[int]
    FIELDS_FIELD_NUMBER: _ClassVar[int]
    ENCRYPTED_FIELD_NUMBER: _ClassVar[int]
    page_count: int
    pages: _containers.RepeatedCompositeFieldContainer[PageInfo]
    fields: _containers.RepeatedCompositeFieldContainer[FormField]
    encrypted: bool
    def __init__(self, page_count: _Optional[int] = ..., pages: _Optional[_Iterable[_Union[PageInfo, _Mapping]]] = ..., fields: _Optional[_Iterable[_Union[FormField, _Mapping]]] = ..., encrypted: bool = ...) -> None: ...

class PageInfo(_message.Message):
    __slots__ = ("width_pt", "height_pt", "rotation")
    WIDTH_PT_FIELD_NUMBER: _ClassVar[int]
    HEIGHT_PT_FIELD_NUMBER: _ClassVar[int]
    ROTATION_FIELD_NUMBER: _ClassVar[int]
    width_pt: float
    height_pt: float
    rotation: int
    def __init__(self, width_pt: _Optional[float] = ..., height_pt: _Optional[float] = ..., rotation: _Optional[int] = ...) -> None: ...

class FormField(_message.Message):
    __slots__ = ("name", "type", "read_only", "pages", "value")
    NAME_FIELD_NUMBER: _ClassVar[int]
    TYPE_FIELD_NUMBER: _ClassVar[int]
    READ_ONLY_FIELD_NUMBER: _ClassVar[int]
    PAGES_FIELD_NUMBER: _ClassVar[int]
    VALUE_FIELD_NUMBER: _ClassVar[int]
    name: str
    type: FormFieldType
    read_only: bool
    pages: _containers.RepeatedScalarFieldContainer[int]
    value: str
    def __init__(self, name: _Optional[str] = ..., type: _Optional[_Union[FormFieldType, str]] = ..., read_only: bool = ..., pages: _Optional[_Iterable[int]] = ..., value: _Optional[str] = ...) -> None: ...

class Output(_message.Message):
    __slots__ = ("output_sha256", "download_url", "expires_at", "page_count", "size", "stats")
    OUTPUT_SHA256_FIELD_NUMBER: _ClassVar[int]
    DOWNLOAD_URL_FIELD_NUMBER: _ClassVar[int]
    EXPIRES_AT_FIELD_NUMBER: _ClassVar[int]
    PAGE_COUNT_FIELD_NUMBER: _ClassVar[int]
    SIZE_FIELD_NUMBER: _ClassVar[int]
    STATS_FIELD_NUMBER: _ClassVar[int]
    output_sha256: str
    download_url: str
    expires_at: _timestamp_pb2.Timestamp
    page_count: int
    size: int
    stats: RenderStats
    def __init__(self, output_sha256: _Optional[str] = ..., download_url: _Optional[str] = ..., expires_at: _Optional[_Union[_timestamp_pb2.Timestamp, _Mapping]] = ..., page_count: _Optional[int] = ..., size: _Optional[int] = ..., stats: _Optional[_Union[RenderStats, _Mapping]] = ...) -> None: ...

class RenderStats(_message.Message):
    __slots__ = ("blocked_requests", "blocked_hosts", "missing_files")
    BLOCKED_REQUESTS_FIELD_NUMBER: _ClassVar[int]
    BLOCKED_HOSTS_FIELD_NUMBER: _ClassVar[int]
    MISSING_FILES_FIELD_NUMBER: _ClassVar[int]
    blocked_requests: int
    blocked_hosts: _containers.RepeatedScalarFieldContainer[str]
    missing_files: int
    def __init__(self, blocked_requests: _Optional[int] = ..., blocked_hosts: _Optional[_Iterable[str]] = ..., missing_files: _Optional[int] = ...) -> None: ...

class RenderOptions(_message.Message):
    __slots__ = ("page_size", "margin", "landscape", "scale", "print_background", "header_template", "footer_template", "prefer_css_page_size", "media", "ready", "timeout_ms", "entry")
    PAGE_SIZE_FIELD_NUMBER: _ClassVar[int]
    MARGIN_FIELD_NUMBER: _ClassVar[int]
    LANDSCAPE_FIELD_NUMBER: _ClassVar[int]
    SCALE_FIELD_NUMBER: _ClassVar[int]
    PRINT_BACKGROUND_FIELD_NUMBER: _ClassVar[int]
    HEADER_TEMPLATE_FIELD_NUMBER: _ClassVar[int]
    FOOTER_TEMPLATE_FIELD_NUMBER: _ClassVar[int]
    PREFER_CSS_PAGE_SIZE_FIELD_NUMBER: _ClassVar[int]
    MEDIA_FIELD_NUMBER: _ClassVar[int]
    READY_FIELD_NUMBER: _ClassVar[int]
    TIMEOUT_MS_FIELD_NUMBER: _ClassVar[int]
    ENTRY_FIELD_NUMBER: _ClassVar[int]
    page_size: PageSize
    margin: Margin
    landscape: bool
    scale: float
    print_background: bool
    header_template: str
    footer_template: str
    prefer_css_page_size: bool
    media: str
    ready: Ready
    timeout_ms: int
    entry: str
    def __init__(self, page_size: _Optional[_Union[PageSize, _Mapping]] = ..., margin: _Optional[_Union[Margin, _Mapping]] = ..., landscape: bool = ..., scale: _Optional[float] = ..., print_background: bool = ..., header_template: _Optional[str] = ..., footer_template: _Optional[str] = ..., prefer_css_page_size: bool = ..., media: _Optional[str] = ..., ready: _Optional[_Union[Ready, _Mapping]] = ..., timeout_ms: _Optional[int] = ..., entry: _Optional[str] = ...) -> None: ...

class PageSize(_message.Message):
    __slots__ = ("name", "custom")
    NAME_FIELD_NUMBER: _ClassVar[int]
    CUSTOM_FIELD_NUMBER: _ClassVar[int]
    name: str
    custom: CustomPageSize
    def __init__(self, name: _Optional[str] = ..., custom: _Optional[_Union[CustomPageSize, _Mapping]] = ...) -> None: ...

class CustomPageSize(_message.Message):
    __slots__ = ("width", "height")
    WIDTH_FIELD_NUMBER: _ClassVar[int]
    HEIGHT_FIELD_NUMBER: _ClassVar[int]
    width: str
    height: str
    def __init__(self, width: _Optional[str] = ..., height: _Optional[str] = ...) -> None: ...

class Margin(_message.Message):
    __slots__ = ("top", "right", "bottom", "left")
    TOP_FIELD_NUMBER: _ClassVar[int]
    RIGHT_FIELD_NUMBER: _ClassVar[int]
    BOTTOM_FIELD_NUMBER: _ClassVar[int]
    LEFT_FIELD_NUMBER: _ClassVar[int]
    top: str
    right: str
    bottom: str
    left: str
    def __init__(self, top: _Optional[str] = ..., right: _Optional[str] = ..., bottom: _Optional[str] = ..., left: _Optional[str] = ...) -> None: ...

class Ready(_message.Message):
    __slots__ = ("flag", "selector", "timeout_ms")
    FLAG_FIELD_NUMBER: _ClassVar[int]
    SELECTOR_FIELD_NUMBER: _ClassVar[int]
    TIMEOUT_MS_FIELD_NUMBER: _ClassVar[int]
    flag: bool
    selector: str
    timeout_ms: int
    def __init__(self, flag: bool = ..., selector: _Optional[str] = ..., timeout_ms: _Optional[int] = ...) -> None: ...

class ConvertOptions(_message.Message):
    __slots__ = ("kind", "page_size", "image_layout")
    KIND_FIELD_NUMBER: _ClassVar[int]
    PAGE_SIZE_FIELD_NUMBER: _ClassVar[int]
    IMAGE_LAYOUT_FIELD_NUMBER: _ClassVar[int]
    kind: ConvertKind
    page_size: PageSize
    image_layout: ImageLayout
    def __init__(self, kind: _Optional[_Union[ConvertKind, str]] = ..., page_size: _Optional[_Union[PageSize, _Mapping]] = ..., image_layout: _Optional[_Union[ImageLayout, str]] = ...) -> None: ...
