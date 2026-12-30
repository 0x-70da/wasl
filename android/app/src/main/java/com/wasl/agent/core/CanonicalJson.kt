package com.wasl.agent.core

import java.time.Instant
import java.time.ZoneOffset
import java.time.format.DateTimeFormatter

/**
 * Byte-exact reproduction of the backend's canonical JSON (Go encoding/json,
 * SetEscapeHTML(false), compact, struct fields in alphabetical order).
 * The device signature covers these bytes, so any drift breaks verification;
 * unit tests pin the escaping rules.
 */
object CanonicalJson {

    /** Go encoding/json string escaping with HTML escaping off. */
    fun escapeString(s: String): String {
        val sb = StringBuilder(s.length + 2)
        sb.append('"')
        for (ch in s) {
            when (ch) {
                '"' -> sb.append("\\\"")
                '\\' -> sb.append("\\\\")
                '\n' -> sb.append("\\n")
                '\r' -> sb.append("\\r")
                '\t' -> sb.append("\\t")
                '\u2028' -> sb.append("\\u2028")
                '\u2029' -> sb.append("\\u2029")
                else -> if (ch < ' ') {
                    sb.append("\\u%04x".format(ch.code))
                } else {
                    sb.append(ch)
                }
            }
        }
        sb.append('"')
        return sb.toString()
    }

    private val secondsFormat: DateTimeFormatter =
        DateTimeFormatter.ofPattern("yyyy-MM-dd'T'HH:mm:ss").withZone(ZoneOffset.UTC)

    /**
     * Go time.RFC3339Nano in UTC: fractional seconds only when non-zero,
     * trailing zeros trimmed. Input is epoch milliseconds (notification
     * postTime), so at most millisecond precision.
     */
    fun rfc3339Nano(epochMillis: Long): String {
        val instant = Instant.ofEpochMilli(epochMillis)
        val base = secondsFormat.format(instant)
        val millis = (epochMillis % 1000).toInt().let { if (it < 0) it + 1000 else it }
        if (millis == 0) return base + "Z"
        val frac = "%03d".format(millis).trimEnd('0')
        return "$base.${frac}Z"
    }

    /** Signed event envelope; field order matches model.SignedEnvelope. */
    fun eventEnvelope(
        clockOffsetSeconds: Long,
        deviceId: String,
        eventId: String,
        nonce: String,
        notificationText: String,
        occurredAtEpochMillis: Long,
        sourcePackage: String,
        timestampSeconds: Long,
    ): String = buildString {
        append("{\"clock_offset_seconds\":").append(clockOffsetSeconds)
        append(",\"device_id\":").append(escapeString(deviceId))
        append(",\"event_id\":").append(escapeString(eventId))
        append(",\"nonce\":").append(escapeString(nonce))
        append(",\"notification_text\":").append(escapeString(notificationText))
        append(",\"occurred_at\":").append(escapeString(rfc3339Nano(occurredAtEpochMillis)))
        append(",\"source_package\":").append(escapeString(sourcePackage))
        append(",\"timestamp\":").append(timestampSeconds)
        append('}')
    }

    /** Registration proof-of-possession envelope; matches model.RegistrationEnvelope. */
    fun registrationEnvelope(
        deviceId: String,
        label: String,
        publicKeyBase64: String,
        timestampSeconds: Long,
    ): String = buildString {
        append("{\"device_id\":").append(escapeString(deviceId))
        append(",\"label\":").append(escapeString(label))
        append(",\"public_key\":").append(escapeString(publicKeyBase64))
        append(",\"timestamp\":").append(timestampSeconds)
        append('}')
    }

    /** Full POST /v1/events request body (field order is irrelevant to Go). */
    fun eventRequestBody(
        eventId: String,
        deviceId: String,
        sourcePackage: String,
        occurredAtEpochMillis: Long,
        notificationText: String,
        timestampSeconds: Long,
        nonce: String,
        clockOffsetSeconds: Long,
        signatureBase64: String,
    ): String = buildString {
        append("{\"event_id\":").append(escapeString(eventId))
        append(",\"device_id\":").append(escapeString(deviceId))
        append(",\"source_package\":").append(escapeString(sourcePackage))
        append(",\"occurred_at\":").append(escapeString(rfc3339Nano(occurredAtEpochMillis)))
        append(",\"notification_text\":").append(escapeString(notificationText))
        append(",\"timestamp\":").append(timestampSeconds)
        append(",\"nonce\":").append(escapeString(nonce))
        append(",\"clock_offset_seconds\":").append(clockOffsetSeconds)
        append(",\"signature\":").append(escapeString(signatureBase64))
        append('}')
    }

    fun registrationRequestBody(
        deviceId: String,
        publicKeyBase64: String,
        label: String,
        timestampSeconds: Long,
        signatureBase64: String,
    ): String = buildString {
        append("{\"device_id\":").append(escapeString(deviceId))
        append(",\"public_key\":").append(escapeString(publicKeyBase64))
        append(",\"label\":").append(escapeString(label))
        append(",\"timestamp\":").append(timestampSeconds)
        append(",\"signature\":").append(escapeString(signatureBase64))
        append('}')
    }
}
