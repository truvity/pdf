package com.truvity.pdf

import com.connectrpc.Code
import com.connectrpc.ResponseMessage
import java.net.URI
import java.net.http.HttpClient
import java.net.http.HttpRequest
import java.net.http.HttpResponse
import java.security.MessageDigest
import kotlin.test.Test
import kotlin.test.assertEquals
import kotlin.test.assertTrue
import kotlinx.coroutines.runBlocking
import org.junit.jupiter.api.Assumptions.assumeTrue
import truvity.pdf.v1.createInputRequest
import truvity.pdf.v1.inspectRequest
import truvity.pdf.v1.renderInlineRequest

/** The client against a local pdf-server: PDF_CLIENT_ENDPOINT is its base URL (just clients-integration). */
private fun <T> ResponseMessage<T>.ok(): T = when (this) {
    is ResponseMessage.Success -> message
    is ResponseMessage.Failure -> throw cause
}

class IntegrationTest {
    private val endpoint = System.getenv("PDF_CLIENT_ENDPOINT").orEmpty()
    private val http = HttpClient.newHttpClient()

    @Test
    fun renderDownloadUploadInspect() = runBlocking {
        assumeTrue(endpoint.isNotEmpty(), "PDF_CLIENT_ENDPOINT is not set")
        val pdf = PdfClients.create(endpoint)

        val rendered = pdf.renderInline(renderInlineRequest {
            bundle = com.google.protobuf.ByteString.copyFromUtf8("<h1>Hello from the Kotlin client</h1>")
        }).ok().output
        assertEquals(1, rendered.pageCount)

        val doc = http.send(HttpRequest.newBuilder(URI(rendered.downloadUrl)).build(), HttpResponse.BodyHandlers.ofByteArray()).body()
        assertEquals("%PDF-", String(doc.copyOf(5)))

        val sha = MessageDigest.getInstance("SHA-256").digest(doc).joinToString("") { "%02x".format(it) }
        val input = pdf.createInput(createInputRequest {
            sha256 = sha
            size = doc.size.toLong()
            contentType = "application/pdf"
        }).ok()
        if (!input.exists) {
            val put = HttpRequest.newBuilder(URI(input.uploadUrl)).PUT(HttpRequest.BodyPublishers.ofByteArray(doc))
            input.uploadHeadersMap.filterKeys { !it.equals("content-length", ignoreCase = true) }.forEach { (k, v) -> put.header(k, v) }
            val resp = http.send(put.build(), HttpResponse.BodyHandlers.ofString())
            assertTrue(resp.statusCode() / 100 == 2, "upload: ${resp.statusCode()} ${resp.body()}")
        }
        val info = pdf.inspect(inspectRequest { inputSha256 = sha }).ok()
        assertEquals(1, info.pageCount)
        assertEquals(false, info.encrypted)
    }

    @Test
    fun badRequestIsAConnectError() = runBlocking {
        assumeTrue(endpoint.isNotEmpty(), "PDF_CLIENT_ENDPOINT is not set")
        val resp = PdfClients.create(endpoint).inspect(inspectRequest { inputSha256 = "not-a-hash" })
        val failure = resp as ResponseMessage.Failure
        assertEquals(Code.INVALID_ARGUMENT, failure.cause.code)
    }
}
