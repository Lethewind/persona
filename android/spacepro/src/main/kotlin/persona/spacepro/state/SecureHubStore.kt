package persona.spacepro.state

import android.content.Context
import android.security.keystore.KeyGenParameterSpec
import android.security.keystore.KeyProperties
import java.nio.charset.StandardCharsets
import java.security.KeyStore
import java.util.Base64
import javax.crypto.Cipher
import javax.crypto.KeyGenerator
import javax.crypto.SecretKey
import javax.crypto.spec.GCMParameterSpec

/**
 * Hardware-backed AndroidKeyStore AES-256-GCM storage for the paired hub bearer token.
 * Non-secret metadata (hubId, address, candidates, fingerprint, systemOrigins, deviceId) lives
 * beside the encrypted blob in private SharedPreferences; any legacy plaintext `token` key is
 * migrated or dropped on read.
 */
object SecureHubStore {
    private const val PREFS_NAME = "persona_spacepro_hub"
    private const val KEYSTORE_PROVIDER = "AndroidKeyStore"
    private const val KEY_ALIAS = "persona_spacepro_hub_token_v1"
    private const val TRANSFORMATION = "AES/GCM/NoPadding"
    private const val GCM_TAG_BITS = 128
    private const val IV_BYTES = 12

    private const val KEY_HUB_ID = "hub_id"
    private const val KEY_ADDRESS = "address"
    private const val KEY_CANDIDATES = "candidates"
    private const val KEY_TOKEN_ENC = "token_enc"
    private const val KEY_TOKEN_LEGACY = "token"
    private const val KEY_FINGERPRINT = "fingerprint"
    private const val KEY_SYSTEM_ORIGINS = "system_origins"
    private const val KEY_DEVICE_ID = "device_id"

    data class StoredHub(
        val hubId: String,
        val address: String,
        val token: String,
        val fingerprint: String?,
        val deviceId: String?,
        val candidates: List<String> = emptyList(),
        val systemOrigins: Set<String> = emptySet(),
    ) {
        override fun toString(): String =
            "StoredHub(hubId=$hubId, address=$address, deviceId=$deviceId, candidates=${candidates.size}, token=<redacted>)"
    }

    fun hasStoredHub(context: Context): Boolean {
        val prefs = context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
        val hasId = !prefs.getString(KEY_HUB_ID, null).isNullOrBlank()
        val hasAddr = !prefs.getString(KEY_ADDRESS, null).isNullOrBlank()
        val hasToken = !prefs.getString(KEY_TOKEN_ENC, null).isNullOrBlank() ||
            !prefs.getString(KEY_TOKEN_LEGACY, null).isNullOrBlank()
        return hasId && hasAddr && hasToken
    }

    fun save(context: Context, hub: StoredHub): Boolean {
        val encrypted = encryptToken(hub.token) ?: return false
        context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE).edit()
            .putString(KEY_HUB_ID, hub.hubId)
            .putString(KEY_ADDRESS, hub.address)
            .putString(KEY_CANDIDATES, hub.candidates.distinct().joinToString("\n"))
            .putString(KEY_TOKEN_ENC, encrypted)
            .remove(KEY_TOKEN_LEGACY)
            .putString(KEY_FINGERPRINT, hub.fingerprint)
            .putStringSet(KEY_SYSTEM_ORIGINS, hub.systemOrigins.toSet())
            .putString(KEY_DEVICE_ID, hub.deviceId)
            .apply()
        return true
    }

    fun load(context: Context): StoredHub? {
        val prefs = context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
        val hubId = prefs.getString(KEY_HUB_ID, null) ?: return null
        val address = prefs.getString(KEY_ADDRESS, null) ?: return null
        val fingerprint = prefs.getString(KEY_FINGERPRINT, null)
        val deviceId = prefs.getString(KEY_DEVICE_ID, null)
        val candidates = prefs.getString(KEY_CANDIDATES, null)
            ?.lineSequence()
            ?.map(String::trim)
            ?.filter(String::isNotEmpty)
            ?.toList()
            .orEmpty()
        val systemOrigins = prefs.getStringSet(KEY_SYSTEM_ORIGINS, emptySet())
            ?.filter(String::isNotBlank)
            ?.toSet()
            .orEmpty()

        val encrypted = prefs.getString(KEY_TOKEN_ENC, null)
        if (!encrypted.isNullOrBlank()) {
            val token = decryptToken(encrypted) ?: return null
            return StoredHub(hubId, address, token, fingerprint, deviceId, candidates, systemOrigins)
        }

        // One-time migration from any legacy plaintext token saved before KeyStore encryption.
        val legacy = prefs.getString(KEY_TOKEN_LEGACY, null) ?: return null
        val migrated = StoredHub(hubId, address, legacy, fingerprint, deviceId, candidates, systemOrigins)
        if (!save(context, migrated)) {
            prefs.edit().remove(KEY_TOKEN_LEGACY).apply()
            return null
        }
        return migrated
    }

    fun clear(context: Context) {
        context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE).edit().clear().apply()
    }

    internal fun encryptToken(plaintext: String): String? = runCatching {
        val key = getOrCreateSecretKey() ?: return null
        encryptWithKey(plaintext, key)
    }.getOrNull()

    internal fun decryptToken(encoded: String): String? = runCatching {
        val key = getExistingSecretKey() ?: return null
        decryptWithKey(encoded, key)
    }.getOrNull()

    internal fun encryptWithKey(plaintext: String, key: SecretKey): String? = runCatching {
        val cipher = Cipher.getInstance(TRANSFORMATION)
        cipher.init(Cipher.ENCRYPT_MODE, key)
        val iv = cipher.iv
        val ciphertext = cipher.doFinal(plaintext.toByteArray(StandardCharsets.UTF_8))
        val combined = ByteArray(iv.size + ciphertext.size)
        System.arraycopy(iv, 0, combined, 0, iv.size)
        System.arraycopy(ciphertext, 0, combined, iv.size, ciphertext.size)
        Base64.getEncoder().encodeToString(combined)
    }.getOrNull()

    internal fun decryptWithKey(encoded: String, key: SecretKey): String? = runCatching {
        val combined = Base64.getDecoder().decode(encoded)
        if (combined.size <= IV_BYTES) return null
        val iv = combined.copyOfRange(0, IV_BYTES)
        val ciphertext = combined.copyOfRange(IV_BYTES, combined.size)
        val cipher = Cipher.getInstance(TRANSFORMATION)
        cipher.init(Cipher.DECRYPT_MODE, key, GCMParameterSpec(GCM_TAG_BITS, iv))
        String(cipher.doFinal(ciphertext), StandardCharsets.UTF_8)
    }.getOrNull()

    private fun getExistingSecretKey(): SecretKey? {
        val ks = KeyStore.getInstance(KEYSTORE_PROVIDER).apply { load(null) }
        return ks.getKey(KEY_ALIAS, null) as? SecretKey
    }

    private fun getOrCreateSecretKey(): SecretKey? {
        getExistingSecretKey()?.let { return it }
        val generator = KeyGenerator.getInstance(KeyProperties.KEY_ALGORITHM_AES, KEYSTORE_PROVIDER)
        val spec = KeyGenParameterSpec.Builder(
            KEY_ALIAS,
            KeyProperties.PURPOSE_ENCRYPT or KeyProperties.PURPOSE_DECRYPT,
        )
            .setBlockModes(KeyProperties.BLOCK_MODE_GCM)
            .setEncryptionPaddings(KeyProperties.ENCRYPTION_PADDING_NONE)
            .setKeySize(256)
            .build()
        generator.init(spec)
        return generator.generateKey()
    }
}
