package com.wasl.agent.core

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

class Ed25519Test {
    private fun hex(s: String): ByteArray =
        s.chunked(2).map { it.toInt(16).toByte() }.toByteArray()

    private fun ByteArray.hex(): String = joinToString("") { "%02x".format(it) }

    // RFC 8032 section 7.1, TEST 1 (empty message).
    @Test
    fun rfc8032Test1() {
        val seed = hex("9d61b19deffd5a60ba844af492ec2cc44449c5697b326919703bac031cae7f60")
        assertEquals(
            "d75a980182b10ab7d54bfed3c964073a0ee172f3daa62325af021a68f707511a",
            Ed25519.publicKey(seed).hex(),
        )
        assertEquals(
            "e5564300c360ac729086e2cc806e828a84877f1eb8e5d974d873e06522490155" +
                "5fb8821590a33bacc61e39701cf9b46bd25bf5f0595bbe24655141438e7a100b",
            Ed25519.sign(seed, ByteArray(0)).hex(),
        )
    }

    // RFC 8032 section 7.1, TEST 2 (1-byte message 0x72).
    @Test
    fun rfc8032Test2() {
        val seed = hex("4ccd089b28ff96da9db6c346ec114e0f5b8a319f35aba624da8cf6ed4fb8a6fb")
        assertEquals(
            "3d4017c3e843895a92b70aa74d1b7ebc9c982ccf2ec4968cc0cd55f12af4660c",
            Ed25519.publicKey(seed).hex(),
        )
        assertEquals(
            "92a009a9f0d4cab8720e820b5f642540a2b27b5416503f8fb3762223ebdb69da" +
                "085ac1e43e15996e458f3613d0f11d8c387b2eaeb4302aeeb00d291612bb0c00",
            Ed25519.sign(seed, byteArrayOf(0x72)).hex(),
        )
    }

    @Test
    fun deterministicAndSeedSensitive() {
        val seed = ByteArray(32) { it.toByte() }
        val msg = "wasl".toByteArray()
        assertEquals(Ed25519.sign(seed, msg).hex(), Ed25519.sign(seed, msg).hex())
        val other = ByteArray(32) { (it + 1).toByte() }
        assertFalse(Ed25519.publicKey(seed).contentEquals(Ed25519.publicKey(other)))
    }
}

class CanonicalJsonTest {
    @Test
    fun goEscapingRules() {
        // HTML escaping off: < > & stay literal. Quotes/backslash/control escaped.
        assertEquals("\"a<b>&c\"", CanonicalJson.escapeString("a<b>&c"))
        assertEquals("\"q\\\"b\\\\\"", CanonicalJson.escapeString("q\"b\\"))
        assertEquals("\"l1\\nl2\\tr\"", CanonicalJson.escapeString("l1\nl2\tr"))
        assertEquals("\"\\u0001\"", CanonicalJson.escapeString("\u0001"))
        assertEquals("\"\\u2028\"", CanonicalJson.escapeString("\u2028"))
        // Arabic passes through unescaped (UTF-8), like Go.
        assertEquals("\"تم الاستلام\"", CanonicalJson.escapeString("تم الاستلام"))
    }

    @Test
    fun rfc3339NanoFormatting() {
        assertEquals("2026-12-30T13:00:00Z", CanonicalJson.rfc3339Nano(1798635600000))
        assertEquals("2026-12-30T13:00:00.12Z", CanonicalJson.rfc3339Nano(1798635600120))
        assertEquals("2026-12-30T13:00:00.123Z", CanonicalJson.rfc3339Nano(1798635600123))
        assertEquals("2026-12-30T13:00:00.1Z", CanonicalJson.rfc3339Nano(1798635600100))
    }

    @Test
    fun eventEnvelopeFieldOrder() {
        val env = CanonicalJson.eventEnvelope(
            clockOffsetSeconds = 5,
            deviceId = "android-abc",
            eventId = "evt_1",
            nonce = "n1",
            notificationText = "received 100.37",
            occurredAtEpochMillis = 1798635600000,
            sourcePackage = "com.egyptianbanks.instapay",
            timestampSeconds = 1798635600,
        )
        assertEquals(
            "{\"clock_offset_seconds\":5,\"device_id\":\"android-abc\"," +
                "\"event_id\":\"evt_1\",\"nonce\":\"n1\"," +
                "\"notification_text\":\"received 100.37\"," +
                "\"occurred_at\":\"2026-12-30T13:00:00Z\"," +
                "\"source_package\":\"com.egyptianbanks.instapay\",\"timestamp\":1798635600}",
            env,
        )
    }

    @Test
    fun registrationEnvelopeFieldOrder() {
        assertEquals(
            "{\"device_id\":\"d1\",\"label\":\"pixel\",\"public_key\":\"AAA=\",\"timestamp\":42}",
            CanonicalJson.registrationEnvelope("d1", "pixel", "AAA=", 42),
        )
    }
}

class ExtractorTest {
    private fun raw(
        pkg: String = Allowlist.INSTAPAY_PACKAGE,
        title: String? = "InstaPay",
        text: String? = "You received EGP 100.37 from Ahmed",
        bigText: String? = null,
        subText: String? = null,
        postTime: Long = 1798635600000,
        groupSummary: Boolean = false,
        ongoing: Boolean = false,
    ) = RawNotification(pkg, "key", title, text, bigText, subText, postTime, groupSummary, ongoing)

    @Test
    fun acceptsAllowlistedPayment() {
        val e = Extractor.extract(raw(), Allowlist.DEFAULT)
        assertNotNull(e)
        assertEquals("InstaPay\nYou received EGP 100.37 from Ahmed", e!!.notificationText)
    }

    @Test
    fun rejectsFakePackage() {
        assertNull(Extractor.extract(raw(pkg = "com.evil.instapay"), Allowlist.DEFAULT))
        assertNull(Extractor.extract(raw(pkg = "com.whatsapp"), Allowlist.DEFAULT))
    }

    @Test
    fun rejectsGroupSummaryOngoingEmptyDigitless() {
        assertNull(Extractor.extract(raw(groupSummary = true), Allowlist.DEFAULT))
        assertNull(Extractor.extract(raw(ongoing = true), Allowlist.DEFAULT))
        assertNull(Extractor.extract(raw(text = "", bigText = null), Allowlist.DEFAULT))
        assertNull(Extractor.extract(raw(text = "Welcome back"), Allowlist.DEFAULT))
        assertNull(Extractor.extract(raw(postTime = 0), Allowlist.DEFAULT))
    }

    @Test
    fun bigTextPreferredAndArabicDigitsAccepted() {
        val e = Extractor.extract(
            raw(text = "short 1", bigText = "تم استلام ٥٠٠٫٣٧ جنيه"),
            Allowlist.DEFAULT,
        )
        assertNotNull(e)
        assertTrue(e!!.notificationText.contains("٥٠٠"))
    }

    @Test
    fun truncationRespectsUtf8Boundary() {
        val long = "EGP 100 " + "ج".repeat(5000)
        val e = Extractor.extract(raw(title = null, text = long), Allowlist.DEFAULT)
        assertNotNull(e)
        assertTrue(e!!.notificationText.toByteArray(Charsets.UTF_8).size <= 4096)
        assertFalse(e.notificationText.contains('\uFFFD'))
    }

    @Test
    fun dedupeHashStableAndSensitive() {
        val a = Extractor.extract(raw(), Allowlist.DEFAULT)!!
        val b = Extractor.extract(raw(), Allowlist.DEFAULT)!!
        assertEquals(a.contentHash, b.contentHash)
        val c = Extractor.extract(raw(postTime = 1798635601000), Allowlist.DEFAULT)!!
        assertFalse(a.contentHash == c.contentHash)
    }

    @Test
    fun allowlistParsing() {
        assertEquals(Allowlist.DEFAULT, Allowlist.parse(""))
        assertEquals(Allowlist.DEFAULT, Allowlist.parse(null))
        assertEquals(
            setOf("com.egyptianbanks.instapay", "com.vodafone.vodafoneCash"),
            Allowlist.parse("com.egyptianbanks.instapay, com.vodafone.vodafoneCash"),
        )
    }
}

class BackoffTest {
    @Test
    fun scheduleCapsAtOneHour() {
        assertEquals(30, Backoff.delaySeconds(1))
        assertEquals(3600, Backoff.delaySeconds(99))
        assertTrue(Backoff.delaySeconds(3) > Backoff.delaySeconds(2))
    }

    @Test
    fun retryableStatuses() {
        assertTrue(Backoff.isRetryableHttp(500))
        assertTrue(Backoff.isRetryableHttp(429))
        assertTrue(Backoff.isRetryableHttp(408))
        assertFalse(Backoff.isRetryableHttp(400))
        assertFalse(Backoff.isRetryableHttp(401))
        assertFalse(Backoff.isRetryableHttp(409))
    }
}
