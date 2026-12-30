package com.wasl.agent

import android.content.Context
import android.content.SharedPreferences
import android.security.keystore.KeyGenParameterSpec
import android.security.keystore.KeyProperties
import android.util.Base64
import com.wasl.agent.core.Allowlist
import com.wasl.agent.core.Ed25519
import java.security.KeyStore
import java.security.SecureRandom
import java.util.UUID
import javax.crypto.Cipher
import javax.crypto.KeyGenerator
import javax.crypto.SecretKey
import javax.crypto.spec.GCMParameterSpec

/**
 * Settings + secrets. The Ed25519 seed and the backend API key are encrypted
 * with an AES-256-GCM key held in Android Keystore (hardware-backed where the
 * device supports it) and stored as ciphertext in SharedPreferences. Nothing
 * secret is hardcoded; backend URL/API key are entered by the owner in the UI.
 */
class Store(context: Context) {
    private val prefs: SharedPreferences =
        context.getSharedPreferences("wasl_agent", Context.MODE_PRIVATE)

    var backendUrl: String
        get() = prefs.getString(KEY_BACKEND_URL, "") ?: ""
        set(v) = prefs.edit().putString(KEY_BACKEND_URL, v.trim().trimEnd('/')).apply()

    var allowInsecureHttp: Boolean
        get() = prefs.getBoolean(KEY_ALLOW_HTTP, false)
        set(v) = prefs.edit().putBoolean(KEY_ALLOW_HTTP, v).apply()

    var allowlistConfig: String
        get() = prefs.getString(KEY_ALLOWLIST, "") ?: ""
        set(v) = prefs.edit().putString(KEY_ALLOWLIST, v.trim()).apply()

    val allowlist: Set<String> get() = Allowlist.parse(allowlistConfig)

    val deviceId: String
        get() {
            var id = prefs.getString(KEY_DEVICE_ID, null)
            if (id.isNullOrEmpty()) {
                id = "android-" + UUID.randomUUID().toString().take(12)
                prefs.edit().putString(KEY_DEVICE_ID, id).apply()
            }
            return id
        }

    var registered: Boolean
        get() = prefs.getBoolean(KEY_REGISTERED, false)
        set(v) = prefs.edit().putBoolean(KEY_REGISTERED, v).apply()

    var clockOffsetSeconds: Long
        get() = prefs.getLong(KEY_CLOCK_OFFSET, 0)
        set(v) = prefs.edit().putLong(KEY_CLOCK_OFFSET, v).apply()

    var lastSentAtMillis: Long
        get() = prefs.getLong(KEY_LAST_SENT, 0)
        set(v) = prefs.edit().putLong(KEY_LAST_SENT, v).apply()

    var lastError: String
        get() = prefs.getString(KEY_LAST_ERROR, "") ?: ""
        set(v) = prefs.edit().putString(KEY_LAST_ERROR, v.take(300)).apply()

    fun apiKey(): String = decrypt(prefs.getString(KEY_API_KEY, null)) ?: ""
    fun setApiKey(value: String) {
        prefs.edit().putString(KEY_API_KEY, encrypt(value.trim())).apply()
    }

    /** Ed25519 seed, generated on first use and stored Keystore-encrypted. */
    fun seed(): ByteArray {
        decryptBytes(prefs.getString(KEY_SEED, null))?.let {
            if (it.size == 32) return it
        }
        val seed = ByteArray(32).also { SecureRandom().nextBytes(it) }
        prefs.edit().putString(KEY_SEED, encryptBytes(seed)).apply()
        registered = false
        return seed
    }

    fun publicKeyBase64(): String =
        Base64.encodeToString(Ed25519.publicKey(seed()), Base64.NO_WRAP)

    fun sign(message: ByteArray): String =
        Base64.encodeToString(Ed25519.sign(seed(), message), Base64.NO_WRAP)

    fun isConfigured(): Boolean = backendUrl.isNotEmpty() && apiKey().isNotEmpty()

    // --- Keystore AES-GCM wrapping ---

    private fun wrappingKey(): SecretKey {
        val ks = KeyStore.getInstance("AndroidKeyStore").apply { load(null) }
        (ks.getEntry(KEYSTORE_ALIAS, null) as? KeyStore.SecretKeyEntry)?.let { return it.secretKey }
        val generator = KeyGenerator.getInstance(KeyProperties.KEY_ALGORITHM_AES, "AndroidKeyStore")
        generator.init(
            KeyGenParameterSpec.Builder(
                KEYSTORE_ALIAS,
                KeyProperties.PURPOSE_ENCRYPT or KeyProperties.PURPOSE_DECRYPT,
            )
                .setBlockModes(KeyProperties.BLOCK_MODE_GCM)
                .setEncryptionPaddings(KeyProperties.ENCRYPTION_PADDING_NONE)
                .setKeySize(256)
                .build(),
        )
        return generator.generateKey()
    }

    private fun encryptBytes(plain: ByteArray): String {
        val cipher = Cipher.getInstance("AES/GCM/NoPadding")
        cipher.init(Cipher.ENCRYPT_MODE, wrappingKey())
        val ct = cipher.doFinal(plain)
        return Base64.encodeToString(cipher.iv, Base64.NO_WRAP) + ":" +
            Base64.encodeToString(ct, Base64.NO_WRAP)
    }

    private fun decryptBytes(stored: String?): ByteArray? {
        if (stored.isNullOrEmpty()) return null
        return try {
            val (ivB64, ctB64) = stored.split(":", limit = 2)
            val cipher = Cipher.getInstance("AES/GCM/NoPadding")
            cipher.init(
                Cipher.DECRYPT_MODE, wrappingKey(),
                GCMParameterSpec(128, Base64.decode(ivB64, Base64.NO_WRAP)),
            )
            cipher.doFinal(Base64.decode(ctB64, Base64.NO_WRAP))
        } catch (e: Exception) {
            null // key invalidated (e.g. lock-screen reset): caller regenerates
        }
    }

    private fun encrypt(plain: String): String =
        if (plain.isEmpty()) "" else encryptBytes(plain.toByteArray(Charsets.UTF_8))

    private fun decrypt(stored: String?): String? =
        decryptBytes(stored)?.toString(Charsets.UTF_8)

    companion object {
        private const val KEYSTORE_ALIAS = "wasl_agent_wrapping_key"
        private const val KEY_BACKEND_URL = "backend_url"
        private const val KEY_ALLOW_HTTP = "allow_insecure_http"
        private const val KEY_ALLOWLIST = "allowlist"
        private const val KEY_DEVICE_ID = "device_id"
        private const val KEY_REGISTERED = "registered"
        private const val KEY_CLOCK_OFFSET = "clock_offset_seconds"
        private const val KEY_LAST_SENT = "last_sent_at"
        private const val KEY_LAST_ERROR = "last_error"
        private const val KEY_API_KEY = "api_key_enc"
        private const val KEY_SEED = "seed_enc"
    }
}
