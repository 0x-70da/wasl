package com.wasl.agent.core

import java.math.BigInteger
import java.security.MessageDigest

/**
 * Self-contained Ed25519 signing (RFC 8032) with no third-party dependencies.
 *
 * Why not Android Keystore / Conscrypt: Ed25519 keys in Android Keystore are
 * not available across the supported Android range (minSdk 26), and provider
 * support for the "Ed25519" Signature algorithm varies by OEM/API level. This
 * implementation is deterministic, works everywhere, and is verified against
 * the RFC 8032 test vectors in unit tests. The 32-byte seed is stored
 * encrypted under an Android Keystore AES-GCM key (see KeyManager); it exists
 * in app memory only briefly while signing.
 *
 * Performance: affine BigInteger arithmetic, a few tens of milliseconds per
 * signature on a phone — irrelevant at payment-notification rates.
 * This is not constant-time; the threat model is a stolen seed file / fake
 * notifications, not a side-channel attacker with the unlocked phone.
 */
object Ed25519 {
    private val P: BigInteger = BigInteger.valueOf(2).pow(255) - BigInteger.valueOf(19)
    private val L: BigInteger =
        BigInteger.valueOf(2).pow(252) + BigInteger("27742317777372353535851937790883648493")
    private val D: BigInteger =
        BigInteger.valueOf(-121665).mod(P) * BigInteger.valueOf(121666).modInverse(P) % P
    private val I: BigInteger = BigInteger.valueOf(2).modPow((P - BigInteger.ONE) / BigInteger.valueOf(4), P)

    private class Point(val x: BigInteger, val y: BigInteger)

    private val B: Point by lazy {
        val by = BigInteger.valueOf(4) * BigInteger.valueOf(5).modInverse(P) % P
        Point(xRecover(by), by)
    }

    private fun xRecover(y: BigInteger): BigInteger {
        val xx = (y * y - BigInteger.ONE) * (D * y * y + BigInteger.ONE).modInverse(P) % P
        var x = xx.modPow((P + BigInteger.valueOf(3)) / BigInteger.valueOf(8), P)
        if ((x * x - xx).mod(P) != BigInteger.ZERO) x = x * I % P
        if (x.testBit(0)) x = P - x
        return x
    }

    private fun add(p: Point, q: Point): Point {
        val t = D * p.x * q.x * p.y * q.y % P
        val x = (p.x * q.y + q.x * p.y) * (BigInteger.ONE + t).modInverse(P) % P
        val y = (p.y * q.y + p.x * q.x) * (BigInteger.ONE - t).modInverse(P) % P
        return Point(x.mod(P), y.mod(P))
    }

    private fun scalarmult(p: Point, e: BigInteger): Point {
        var result = Point(BigInteger.ZERO, BigInteger.ONE)
        var addend = p
        var scalar = e
        while (scalar > BigInteger.ZERO) {
            if (scalar.testBit(0)) result = add(result, addend)
            addend = add(addend, addend)
            scalar = scalar.shiftRight(1)
        }
        return result
    }

    private fun encodeInt(y: BigInteger): ByteArray {
        val out = ByteArray(32)
        var v = y
        for (i in 0 until 32) {
            out[i] = (v and BigInteger.valueOf(0xff)).toInt().toByte()
            v = v.shiftRight(8)
        }
        return out
    }

    private fun encodePoint(p: Point): ByteArray {
        val out = encodeInt(p.y)
        if (p.x.testBit(0)) out[31] = (out[31].toInt() or 0x80).toByte()
        return out
    }

    private fun sha512(data: ByteArray): ByteArray =
        MessageDigest.getInstance("SHA-512").digest(data)

    private fun hint(data: ByteArray): BigInteger {
        val h = sha512(data)
        var acc = BigInteger.ZERO
        for (i in h.indices.reversed()) {
            acc = acc.shiftLeft(8) + BigInteger.valueOf((h[i].toInt() and 0xff).toLong())
        }
        return acc
    }

    private fun clamp(h: ByteArray): BigInteger {
        val a = h.copyOfRange(0, 32)
        a[0] = (a[0].toInt() and 248).toByte()
        a[31] = (a[31].toInt() and 63).toByte()
        a[31] = (a[31].toInt() or 64).toByte()
        var acc = BigInteger.ZERO
        for (i in a.indices.reversed()) {
            acc = acc.shiftLeft(8) + BigInteger.valueOf((a[i].toInt() and 0xff).toLong())
        }
        return acc
    }

    /** Public key (32 bytes) for a 32-byte seed. */
    fun publicKey(seed: ByteArray): ByteArray {
        require(seed.size == 32) { "seed must be 32 bytes" }
        val a = clamp(sha512(seed))
        return encodePoint(scalarmult(B, a))
    }

    /** Detached signature (64 bytes) of [message] under the 32-byte [seed]. */
    fun sign(seed: ByteArray, message: ByteArray): ByteArray {
        require(seed.size == 32) { "seed must be 32 bytes" }
        val h = sha512(seed)
        val a = clamp(h)
        val prefix = h.copyOfRange(32, 64)
        val pub = encodePoint(scalarmult(B, a))
        val r = hint(prefix + message) % L
        val rEncoded = encodePoint(scalarmult(B, r))
        val k = hint(rEncoded + pub + message) % L
        val s = (r + k * a) % L
        return rEncoded + encodeInt(s)
    }
}
