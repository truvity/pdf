package com.truvity.pdf

import kotlin.test.Test
import kotlin.test.assertEquals
import truvity.pdf.v1.Pdf

class SmokeTest {
    @Test
    fun serviceDescriptorHasEightMethods() {
        val service = Pdf.getDescriptor().services.single()
        assertEquals("truvity.pdf.v1.PdfService", service.fullName)
        assertEquals(
            listOf("CreateInput", "Render", "RenderInline", "Convert", "Merge", "FillForm", "Thumbnail", "Inspect"),
            service.methods.map { it.name },
        )
    }

    @Test
    fun clientBuilds() {
        PdfClients.create("http://127.0.0.1:1")
    }
}
