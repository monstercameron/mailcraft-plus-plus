// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
package work.mailcraft.personal

import android.app.Activity
import android.app.KeyguardManager
import android.content.Context
import android.hardware.biometrics.BiometricManager
import android.hardware.biometrics.BiometricPrompt
import android.os.CancellationSignal
import android.security.keystore.KeyGenParameterSpec
import android.security.keystore.KeyProperties
import android.util.Base64
import java.security.KeyPair
import java.security.KeyPairGenerator
import java.security.KeyStore
import java.security.MessageDigest
import java.security.PrivateKey
import java.security.Signature
import java.security.spec.ECGenParameterSpec
import kotlin.coroutines.resume
import kotlin.coroutines.resumeWithException
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.suspendCancellableCoroutine
import kotlinx.coroutines.withContext

internal class UnlockDismissed: Exception()

// Remember only a device signing key. Reader tokens, passwords and verification
// codes never enter preferences. Without enrolled biometrics, locked mode uses
// a temporary key which cannot be recovered after leaving the reader.
internal class PhoneKey private constructor(
    val locked: Boolean,
    private val alias: String?,
    private val pair: KeyPair,
) {
    val biometric get() = locked && alias != null
    val publicKey: String = Base64.encodeToString(pair.public.encoded, Base64.NO_WRAP)
    val id: String = MessageDigest.getInstance("SHA-256").digest(publicKey.toByteArray())
        .joinToString("") { "%02x".format(it.toInt() and 255) }

    companion object {
        private const val AUTO = "reader_auto_v1"
        private const val BIO = "reader_biometric_v1"
        private const val STRONG = BiometricManager.Authenticators.BIOMETRIC_STRONG
        private fun store() = KeyStore.getInstance("AndroidKeyStore").apply { load(null) }
        private fun prefs(c: Context) = c.getSharedPreferences("reader_device", Context.MODE_PRIVATE)
        fun lockEnabled(c: Context) = prefs(c).getBoolean("locked", false)
        fun remembered(c: Context) = prefs(c).getBoolean("remembered", false)
        fun canScan(c: Context) =
            c.getSystemService(BiometricManager::class.java)?.canAuthenticate(STRONG) == BiometricManager.BIOMETRIC_SUCCESS

        fun restore(c: Context): PhoneKey? {
            if (!remembered(c)) return null
            val locked = lockEnabled(c)
            val name = if (locked) BIO else AUTO
            val ks = store()
            val key = ks.getKey(name, null) as? PrivateKey ?: return null
            val cert = ks.getCertificate(name) ?: return null
            return PhoneKey(locked, name, KeyPair(cert.publicKey, key))
        }

        fun forLogin(c: Context, locked: Boolean): PhoneKey {
            // Reuse the public identity for password fallback. A key invalidated
            // by enrollment changes must be replaced after full sign-in.
            val existing = runCatching {
                restore(c)?.also { Signature.getInstance("SHA256withECDSA").initSign(it.pair.private) }
            }.getOrNull()
            return existing ?: create(c, locked)
        }

        fun create(c: Context, locked: Boolean): PhoneKey {
            val curve = ECGenParameterSpec("secp256r1")
            if (locked && !canScan(c)) {
                val ephemeral = KeyPairGenerator.getInstance("EC").apply { initialize(curve) }
                return PhoneKey(true, null, ephemeral.generateKeyPair())
            }
            val alias = if (locked) BIO else AUTO
            val spec = KeyGenParameterSpec.Builder(alias, KeyProperties.PURPOSE_SIGN)
                .setAlgorithmParameterSpec(curve)
                .setDigests(KeyProperties.DIGEST_SHA256)
            if (locked) {
                spec.setUserAuthenticationRequired(true)
                    .setUserAuthenticationParameters(0, KeyProperties.AUTH_BIOMETRIC_STRONG)
                    .setInvalidatedByBiometricEnrollment(true)
            } else if (c.getSystemService(KeyguardManager::class.java)?.isDeviceSecure == true) {
                spec.setUnlockedDeviceRequired(true)
            }
            val generator = KeyPairGenerator.getInstance("EC", "AndroidKeyStore")
            generator.initialize(spec.build())
            return PhoneKey(locked, alias, generator.generateKeyPair())
        }

        fun forget(c: Context) {
            prefs(c).edit().remove("remembered").apply()
            runCatching { store().deleteEntry(AUTO) }
            runCatching { store().deleteEntry(BIO) }
        }
    }

    fun remember(c: Context) {
        check(prefs(c).edit().putBoolean("locked", locked)
            .putBoolean("remembered", alias != null).commit())
        runCatching { store().deleteEntry(if (locked) AUTO else BIO) }
    }

    private suspend fun authorize(activity: Activity, operation: Signature): Signature =
        suspendCancellableCoroutine { result ->
            val signal = CancellationSignal()
            result.invokeOnCancellation { signal.cancel() }
            fun cancelled() {
                if (result.isActive) result.resumeWithException(UnlockDismissed())
            }
            val prompt = BiometricPrompt.Builder(activity)
                .setTitle("Unlock MailCraft++")
                .setSubtitle("Use your fingerprint or face")
                .setAllowedAuthenticators(STRONG)
                .setNegativeButton("Cancel", activity.mainExecutor) { _, _ -> cancelled() }
                .build()
            prompt.authenticate(BiometricPrompt.CryptoObject(operation), signal, activity.mainExecutor,
                object : BiometricPrompt.AuthenticationCallback() {
                    override fun onAuthenticationError(code: Int, message: CharSequence) = cancelled()
                    override fun onAuthenticationSucceeded(auth: BiometricPrompt.AuthenticationResult) {
                        val signed = auth.cryptoObject?.signature
                        if (signed == null) cancelled()
                        else if (result.isActive) result.resume(signed)
                    }
                })
        }

    suspend fun resume(activity: Activity, replacement: PhoneKey? = null): String {
        val (nonce, operation) = withContext(Dispatchers.IO) {
            val signature = Signature.getInstance("SHA256withECDSA").apply { initSign(pair.private) }
            Relay.challenge(id) to signature
        }
        val signer = if (biometric) authorize(activity, operation) else operation
        return withContext(Dispatchers.IO) {
            val proof = listOf("MailCraft reader v1", BuildConfig.ORIGIN, id, nonce,
                replacement?.publicKey.orEmpty()).joinToString("\n")
            signer.update(proof.toByteArray())
            val token = Relay.resume(this@PhoneKey, nonce,
                Base64.encodeToString(signer.sign(), Base64.NO_WRAP), replacement)
            replacement?.remember(activity.applicationContext)
            token
        }
    }
}
