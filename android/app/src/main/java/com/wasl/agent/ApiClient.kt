package com.wasl.agent

import com.wasl.agent.core.CanonicalJson
import java.io.OutputStreamWriter
import java.net.HttpURLConnection
import java.net.URL
import java.security.SecureRandom
import java.time.Instant

data class ApiResult(val status: Int, val body: String) {
    val ok: Boolean get() = status in 200..299
}

/**
 * Talks to the Wasl backend exactly per the MVP-1 contract. Signing happens
 * here, at submission time, with a fresh timestamp+nonce (backend enforces a
 * ±5 minute window and nonce replay protection).
 */
class ApiClient(private val store: Store) {

    private fun baseUrl(): String {
        val url = store.backendUrl
        require(url.isNotEmpty()) { "backend URL not configured" }
        require(url.startsWith("https://") || (store.allowInsecureHttp && url.startsWith("http://"))) {
            "backend URL must be https (enable LAN/dev http explicitly for local testing)"
        }
        return url
    }

    private fun post(path: String, jsonBody: String): ApiResult {
        val conn = URL(baseUrl() + path).openConnection() as HttpURLConnection
        try {
            conn.requestMethod = "POST"
            conn.connectTimeout = 10_000
            conn.readTimeout = 15_000
            conn.doOutput = true
            conn.setRequestProperty("Content-Type", "application/json")
            conn.setRequestProperty("Authorization", "Bearer " + store.apiKey())
            OutputStreamWriter(conn.outputStream, Charsets.UTF_8).use { it.write(jsonBody) }
            val status = conn.responseCode
            val stream = if (status in 200..299) conn.inputStream else conn.errorStream
            val body = stream?.bufferedReader(Charsets.UTF_8)?.use { it.readText() } ?: ""
            return ApiResult(status, body.take(2000))
        } finally {
            conn.disconnect()
        }
    }

    /**
     * Estimate device clock offset (device - server, seconds) from the health
     * endpoint and persist it. Returns the offset used for signing.
     */
    fun refreshClockOffset(): Long {
        val conn = URL(baseUrl() + "/v1/health").openConnection() as HttpURLConnection
        try {
            conn.connectTimeout = 10_000
            conn.readTimeout = 10_000
            val before = System.currentTimeMillis()
            val body = conn.inputStream.bufferedReader(Charsets.UTF_8).use { it.readText() }
            val after = System.currentTimeMillis()
            val serverTime = Regex("\"time\"\\s*:\\s*\"([^\"]+)\"").find(body)?.groupValues?.get(1)
                ?: return store.clockOffsetSeconds
            val serverMillis = Instant.parse(serverTime).toEpochMilli()
            val midpoint = (before + after) / 2
            val offset = (midpoint - serverMillis) / 1000
            store.clockOffsetSeconds = offset
            return offset
        } catch (e: Exception) {
            return store.clockOffsetSeconds
        } finally {
            conn.disconnect()
        }
    }

    fun registerDevice(label: String): ApiResult {
        val offset = refreshClockOffset()
        val timestamp = System.currentTimeMillis() / 1000
        val envelope = CanonicalJson.registrationEnvelope(
            deviceId = store.deviceId,
            label = label,
            publicKeyBase64 = store.publicKeyBase64(),
            timestampSeconds = timestamp - offset, // server-time based freshness
        )
        val body = CanonicalJson.registrationRequestBody(
            deviceId = store.deviceId,
            publicKeyBase64 = store.publicKeyBase64(),
            label = label,
            timestampSeconds = timestamp - offset,
            signatureBase64 = store.sign(envelope.toByteArray(Charsets.UTF_8)),
        )
        val result = post("/v1/devices/register", body)
        if (result.ok) store.registered = true
        return result
    }

    fun submitEvent(event: QueuedEvent): ApiResult {
        val offset = store.clockOffsetSeconds
        val timestamp = System.currentTimeMillis() / 1000
        val nonceBytes = ByteArray(16).also { SecureRandom().nextBytes(it) }
        val nonce = nonceBytes.joinToString("") { "%02x".format(it) }
        val envelope = CanonicalJson.eventEnvelope(
            clockOffsetSeconds = offset,
            deviceId = store.deviceId,
            eventId = event.eventId,
            nonce = nonce,
            notificationText = event.notificationText,
            occurredAtEpochMillis = event.occurredAtMillis,
            sourcePackage = event.sourcePackage,
            timestampSeconds = timestamp,
        )
        val body = CanonicalJson.eventRequestBody(
            eventId = event.eventId,
            deviceId = store.deviceId,
            sourcePackage = event.sourcePackage,
            occurredAtEpochMillis = event.occurredAtMillis,
            notificationText = event.notificationText,
            timestampSeconds = timestamp,
            nonce = nonce,
            clockOffsetSeconds = offset,
            signatureBase64 = store.sign(envelope.toByteArray(Charsets.UTF_8)),
        )
        return post("/v1/events", body)
    }
}
