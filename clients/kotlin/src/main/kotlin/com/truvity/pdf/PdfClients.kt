package com.truvity.pdf

import com.connectrpc.ProtocolClientConfig
import com.connectrpc.extensions.GoogleJavaProtobufStrategy
import com.connectrpc.impl.ProtocolClient
import com.connectrpc.okhttp.ConnectOkHttpClient
import com.connectrpc.protocols.NetworkProtocol
import okhttp3.OkHttpClient
import truvity.pdf.v1.PdfServiceClient

/** Builds the generated [PdfServiceClient] for a service at [host] (an origin such as `https://pdf.example.com`). */
object PdfClients {
    /**
     * Speaks Connect with binary protobuf over HTTP/1.1 or HTTP/2, whichever [http] negotiates.
     * Pass your own [OkHttpClient] for timeouts, proxies, TLS settings or request signing.
     */
    @JvmStatic
    @JvmOverloads
    fun create(host: String, http: OkHttpClient = OkHttpClient()): PdfServiceClient {
        val config = ProtocolClientConfig(
            host = host,
            serializationStrategy = GoogleJavaProtobufStrategy(),
            networkProtocol = NetworkProtocol.CONNECT,
        )
        return PdfServiceClient(ProtocolClient(ConnectOkHttpClient(http), config))
    }
}
