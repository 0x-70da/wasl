package com.wasl.agent.core

import java.security.MessageDigest

/** Raw fields lifted from a StatusBarNotification by the listener service. */
data class RawNotification(
    val packageName: String,
    val notificationKey: String,
    val title: String?,
    val text: String?,
    val bigText: String?,
    val subText: String?,
    val postTimeMillis: Long,
    val isGroupSummary: Boolean,
    val isOngoing: Boolean,
)

/** A notification that passed the allowlist/extraction gates. */
data class ExtractedEvent(
    val sourcePackage: String,
    val notificationText: String,
    val occurredAtMillis: Long,
    val contentHash: String,
)

object Allowlist {
    /** Real InstaPay Egypt package (Egyptian Banks Company, Play listing). */
    const val INSTAPAY_PACKAGE = "com.egyptianbanks.instapay"

    val DEFAULT: Set<String> = setOf(INSTAPAY_PACKAGE)

    /** Parse a comma/whitespace separated config value; empty means default. */
    fun parse(config: String?): Set<String> {
        if (config.isNullOrBlank()) return DEFAULT
        val parsed = config.split(',', ' ', '\n', ';')
            .map { it.trim() }
            .filter { it.isNotEmpty() }
            .toSet()
        return if (parsed.isEmpty()) DEFAULT else parsed
    }
}

object Extractor {
    /** Backend rejects notification_text over 4096 bytes. */
    const val MAX_TEXT_BYTES = 4096

    /**
     * Returns null for anything that must never leave the phone:
     * non-allowlisted package (fake-message defense), group summaries,
     * ongoing notifications, empty/malformed text.
     */
    fun extract(raw: RawNotification, allowlist: Set<String>): ExtractedEvent? {
        if (raw.packageName !in allowlist) return null
        if (raw.isGroupSummary || raw.isOngoing) return null
        if (raw.postTimeMillis <= 0) return null

        val body = firstNonBlank(raw.bigText, raw.text, raw.subText) ?: return null
        val title = raw.title?.trim().orEmpty()
        val composed = when {
            title.isEmpty() -> body
            body.startsWith(title) -> body
            else -> "$title\n$body"
        }.trim()
        if (composed.isEmpty()) return null
        // Require at least one digit: payment notifications carry an amount;
        // this drops OTP/marketing noise from the same app. (Arabic-Indic
        // digits count.)
        if (composed.none { it.isDigit() || it in '\u0660'..'\u0669' || it in '\u06F0'..'\u06F9' }) {
            return null
        }
        val text = truncateUtf8(composed, MAX_TEXT_BYTES)
        return ExtractedEvent(
            sourcePackage = raw.packageName,
            notificationText = text,
            occurredAtMillis = raw.postTimeMillis,
            contentHash = contentHash(raw.packageName, raw.postTimeMillis, text),
        )
    }

    private fun firstNonBlank(vararg values: String?): String? =
        values.firstOrNull { !it.isNullOrBlank() }?.trim()

    /** Truncate to at most [maxBytes] UTF-8 bytes without splitting a code point. */
    fun truncateUtf8(s: String, maxBytes: Int): String {
        val bytes = s.toByteArray(Charsets.UTF_8)
        if (bytes.size <= maxBytes) return s
        var end = maxBytes
        // Back off while the cut lands inside a multi-byte sequence.
        while (end > 0 && (bytes[end].toInt() and 0xC0) == 0x80) end--
        return String(bytes, 0, end, Charsets.UTF_8).trimEnd()
    }

    /**
     * On-device dedupe key. Mirrors the server event-hash inputs (package,
     * occurred_at, text) so reposts/updates of the same notification collapse
     * before they ever reach the network.
     */
    fun contentHash(sourcePackage: String, occurredAtMillis: Long, text: String): String {
        val input = "$sourcePackage\u0000$occurredAtMillis\u0000$text"
        val digest = MessageDigest.getInstance("SHA-256")
            .digest(input.toByteArray(Charsets.UTF_8))
        return digest.joinToString("") { "%02x".format(it) }
    }
}

object Backoff {
    private val SCHEDULE_SECONDS = longArrayOf(30, 60, 120, 300, 600, 1800, 3600)

    /** Delay before retry number [attempt] (1-based), capped at 1h. */
    fun delaySeconds(attempt: Int): Long =
        SCHEDULE_SECONDS[(attempt - 1).coerceIn(0, SCHEDULE_SECONDS.lastIndex)]

    /** HTTP statuses worth retrying; other 4xx are permanent (dead-letter). */
    fun isRetryableHttp(status: Int): Boolean =
        status == 408 || status == 429 || status >= 500
}
