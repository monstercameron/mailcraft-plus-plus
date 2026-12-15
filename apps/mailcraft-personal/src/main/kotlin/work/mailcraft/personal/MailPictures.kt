// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
package work.mailcraft.personal

import android.content.Context
import android.graphics.Bitmap
import android.graphics.BitmapFactory
import android.security.keystore.KeyGenParameterSpec
import android.security.keystore.KeyProperties
import android.util.Base64
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.suspendCancellableCoroutine
import kotlin.coroutines.resume
import okhttp3.Call
import okhttp3.Callback
import okhttp3.Response
import okhttp3.CookieJar
import java.io.IOException
import okhttp3.Dns
import okhttp3.HttpUrl
import okhttp3.HttpUrl.Companion.toHttpUrlOrNull
import okhttp3.OkHttpClient
import okhttp3.Protocol
import okhttp3.Request
import java.io.ByteArrayOutputStream
import java.net.InetAddress
import java.net.Proxy
import java.net.UnknownHostException
import java.security.KeyStore
import java.util.concurrent.TimeUnit
import javax.crypto.KeyGenerator
import javax.crypto.Mac
import javax.crypto.SecretKey

internal enum class PictureChoice { Ask, Once, Allow, Block }

// A keyed tag for this device, relay, message and exact image set. Store no
// addresses or mail content. A changed image list requires a new decision.
internal class PictureMemory(context: Context, id: String, sources: List<String>) {
    private val prefs = context.getSharedPreferences("message_images", Context.MODE_PRIVATE)
    private val tags = runCatching {
        val mac = Mac.getInstance("HmacSHA256").apply { init(secret()) }
        val data = (listOf(BuildConfig.ORIGIN, id) + sources).joinToString("\u0000").toByteArray()
        fun tag(value: Byte): String {
            mac.update(value)
            return Base64.encodeToString(mac.doFinal(data), Base64.NO_WRAP)
        }
        tag(1) to tag(2)
    }.getOrNull()

    fun choice(): PictureChoice {
        val (allow, block) = tags ?: return PictureChoice.Ask
        return when {
            prefs.contains(block) -> PictureChoice.Block
            prefs.contains(allow) -> PictureChoice.Allow
            else -> PictureChoice.Ask
        }
    }

    fun set(choice: PictureChoice): Boolean {
        val (allow, block) = tags ?: return false
        val edit = prefs.edit().remove(allow).remove(block)
        if (choice == PictureChoice.Block) edit.putBoolean(block, true)
        if (choice == PictureChoice.Allow) edit.putBoolean(allow, true)
        edit.apply()
        return true
    }

    companion object {
        private const val ALIAS = "reader_picture_choice_v1"
        @Synchronized
        private fun secret(): SecretKey {
            val store = KeyStore.getInstance("AndroidKeyStore").apply { load(null) }
            return store.getKey(ALIAS, null) as? SecretKey ?: KeyGenerator.getInstance("HmacSHA256", "AndroidKeyStore").run {
                init(KeyGenParameterSpec.Builder(ALIAS, KeyProperties.PURPOSE_SIGN).build())
                generateKey()
            }
        }
    }
}

internal object MailPictures {
    private const val LIMIT = 2 * 1024 * 1024
    private val types = setOf("image/png", "image/jpeg", "image/gif", "image/webp")

    // Domain names only. No implicit scheme, user info, unusual ports, LAN
    // suffixes, app endpoints or numeric addresses (which bypass custom DNS).
    fun web(raw: String): HttpUrl? {
        if (raw.length !in 10..4096 || !raw.startsWith("https://", true) ||
            raw.any { it.code !in 33..126 || it == '\\' }) return null
        val url = raw.toHttpUrlOrNull() ?: return null
        val host = url.host
        if (!url.isHttps || url.port != 443 || url.username.isNotEmpty() || url.password.isNotEmpty() ||
            host == BuildConfig.ORIGIN.toHttpUrlOrNull()?.host || host.length > 253 ||
            !host.matches(Regex("[a-z0-9.-]+[.][a-z][a-z0-9-]+")) ||
            host.split('.').any { it.isEmpty() || it.length > 63 || it.startsWith('-') || it.endsWith('-') } ||
            host.substringAfterLast('.') in setOf("localhost","internal","home","lan","local","onion","arpa")) return null
        return url
    }

    fun publicAddress(address: InetAddress): Boolean {
        if (address.isAnyLocalAddress || address.isLoopbackAddress || address.isLinkLocalAddress ||
            address.isSiteLocalAddress || address.isMulticastAddress) return false
        val b = address.address.map { it.toInt() and 255 }
        if (b.size == 16) {
            // Global unicast only, excluding transition and documentation ranges.
            return b[0] in 32..63 && !(b[0] == 32 && (b[1] == 2 ||
                (b[1] == 1 && (b[2] < 2 || (b[2] == 13 && b[3] == 184))))) &&
                !(b[0] == 63 && b[1] == 255 && b[2] < 16)
        }
        if (b.size != 4) return false
        return b[0] in 1..223 && b[0] != 127 &&
            !(b[0] == 100 && b[1] in 64..127) &&
            !(b[0] == 192 && (b[1] == 0 || (b[1] == 88 && b[2] == 99))) &&
            !(b[0] == 198 && (b[1] in 18..19 || (b[1] == 51 && b[2] == 100))) &&
            !(b[0] == 203 && b[1] == 0 && b[2] == 113)
    }

    // This is the HTTP client's own resolver. The socket uses these checked
    // addresses without a second resolution. No cookies or relay credentials.
    private val client by lazy {
        OkHttpClient.Builder().dns(object : Dns {
            override fun lookup(hostname: String): List<InetAddress> {
                val ips = Dns.SYSTEM.lookup(hostname)
                if (ips.isEmpty() || !ips.all(::publicAddress)) throw UnknownHostException()
                return ips
            }
        }).cookieJar(CookieJar.NO_COOKIES).proxy(Proxy.NO_PROXY)
            .protocols(listOf(Protocol.HTTP_1_1))
            .retryOnConnectionFailure(false).followRedirects(false).followSslRedirects(false)
            .callTimeout(9, TimeUnit.SECONDS).connectTimeout(5, TimeUnit.SECONDS).build()
    }

    suspend fun fetch(source: String): ByteArray? {
        currentCoroutineContext().ensureActive()
        if (source.startsWith("inline:")) return Base64.decode(source.substring(7), Base64.NO_WRAP)
        val url = web(source) ?: return null
        val request = Request.Builder().url(url).header("Accept", types.joinToString(", "))
            .header("Accept-Encoding", "identity").header("Cache-Control", "no-store")
            .header("User-Agent", "MailCraft").build()
        return suspendCancellableCoroutine { result ->
            val call = client.newCall(request)
            result.invokeOnCancellation { call.cancel() }
            call.enqueue(object : Callback {
                override fun onFailure(call: Call, e: IOException) { result.resume(null) }
                override fun onResponse(call: Call, response: Response) {
                    val bytes = try { response.use { readResponse(it) } } catch (_: IOException) { null }
                    result.resume(bytes)
                }
            })
        }
    }

    internal fun readResponse(response: Response): ByteArray? {
        if (response.code != 200 || response.body.contentType()?.toString()?.substringBefore(';')?.lowercase() !in types ||
            response.body.contentLength() > LIMIT) return null
        val stream = response.body.byteStream()
        val output = ByteArrayOutputStream()
        val buffer = ByteArray(16384)
        while (true) {
            val n = stream.read(buffer)
            if (n < 0) break
            if (n == 0 || output.size() + n > LIMIT) return null
            output.write(buffer, 0, n)
        }
        return output.toByteArray()
    }

    fun decode(bytes: ByteArray): Bitmap? {
        if (bytes.size !in 12..LIMIT) return null
        val png = bytes[0] == 0x89.toByte() && String(bytes, 1, 7, Charsets.US_ASCII) == "PNG\r\n\u001a\n"
        val jpeg = bytes[0] == 0xff.toByte() && bytes[1] == 0xd8.toByte() && bytes[2] == 0xff.toByte()
        val gif = String(bytes, 0, 6, Charsets.US_ASCII) in setOf("GIF87a", "GIF89a")
        val webp = String(bytes, 0, 4, Charsets.US_ASCII) == "RIFF" &&
            String(bytes, 8, 4, Charsets.US_ASCII) == "WEBP"
        if (!png && !jpeg && !gif && !webp) return null
        val options = BitmapFactory.Options().apply { inJustDecodeBounds = true }
        BitmapFactory.decodeByteArray(bytes, 0, bytes.size, options)
        val w = options.outWidth
        val h = options.outHeight
        if (options.outMimeType !in types || w !in 3..8192 || h !in 3..8192 || w.toLong()*h > 16_000_000L) return null
        options.inJustDecodeBounds = false
        options.inScaled = false
        options.inSampleSize = 1
        while (maxOf(w,h)/options.inSampleSize > 960 || w.toLong()*h/options.inSampleSize/options.inSampleSize > 480000)
            options.inSampleSize *= 2
        return BitmapFactory.decodeByteArray(bytes, 0, bytes.size, options)
    }
}
