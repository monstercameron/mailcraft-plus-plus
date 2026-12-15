// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
package work.mailcraft.personal

import java.io.ByteArrayOutputStream
import java.io.IOException
import java.net.Proxy
import java.net.URL
import javax.net.ssl.HttpsURLConnection
import org.json.JSONObject

data class ReaderState(
    val alerts:Boolean=false, val lockEnabled:Boolean=false, val screen:String="inbox", val rows:List<MailRow> = emptyList(), val detail:MailRow?=null,
    val query:String="", val more:Boolean=false, val busy:Boolean=false, val notice:String="",
    val folders:List<String> = emptyList(), val folder:String=""
)
class MailRow(
    val id:String, val sender:String, val email:String, val subject:String, val preview:String,
    val body:String, val summary:String, val folder:String, val date:Long, val important:Boolean,
    val read:Boolean, val due:String, val code:String, val excluded:Boolean, val categories:List<String>, val rich:String=""
)
class Page(val snapshot:String,val next:Int,val folders:List<String>,val rows:List<MailRow>)
class RelayError(val status:Int): IOException()

internal object Codec {
    init { System.loadLibrary("personal_reader") }
    external fun unpack(bytes:ByteArray,detail:Int):Array<String>
}

internal object Relay {
    private const val MAX = 13 * 1024 * 1024

    private fun <T> post(route:String, token:String, json:JSONObject, publicKey:String?=null, read:(HttpsURLConnection)->T):T {
        val origin=BuildConfig.ORIGIN
        val c=URL("$origin/reader/v1/$route").openConnection(Proxy.NO_PROXY) as HttpsURLConnection
        try {
            c.instanceFollowRedirects=false
            c.useCaches=false
            c.connectTimeout=10000
            c.readTimeout=20000
            c.doOutput=true
            c.requestMethod="POST"
            c.setRequestProperty("Content-Type","application/json")
            c.setRequestProperty("X-Personal-Mail","1")
            c.setRequestProperty("Origin",origin)
            c.setRequestProperty("User-Agent","MailCraft Android")
            if(publicKey!=null)c.setRequestProperty("X-Reader-Key",publicKey)
            if(token.isNotEmpty()) c.setRequestProperty("Authorization","Bearer $token")
            val data=json.toString().toByteArray()
            c.setFixedLengthStreamingMode(data.size)
            try { c.outputStream.use {it.write(data)} } finally {data.fill(0)}
            val expected=if(route=="page") 200 else 204
            if(c.responseCode!=expected) throw RelayError(c.responseCode)
            return read(c)
        } finally { c.disconnect() }
    }
    fun login(password:String,code:String):String =
        post("login","",JSONObject().put("password",password).put("code",code)) {
            it.getHeaderField("X-Reader-Token")?.takeIf { value -> value.matches(Regex("[a-f0-9]{64}")) }
                ?: throw RelayError(502)
        }
    fun enroll(password:String,code:String,key:PhoneKey):String =
        post("login","",JSONObject().put("password",password).put("code",code),key.publicKey) {
            if(it.field("X-Reader-Device")!=key.id)throw RelayError(502)
            it.field("X-Reader-Token")
        }

    fun challenge(id:String):String =
        post("challenge","",JSONObject().put("id",id)) { it.field("X-Reader-Challenge") }

    fun resume(key:PhoneKey,nonce:String,proof:String,replacement:PhoneKey?):String =
        post("resume","",JSONObject().put("id",key.id).put("nonce",nonce)
            .put("signature",proof).put("replacement",replacement?.publicKey.orEmpty())) {
            if(it.field("X-Reader-Device")!=(replacement?:key).id)throw RelayError(502)
            it.field("X-Reader-Token")
        }

    fun pause(token:String) = post("pause",token,JSONObject()) { Unit }
    fun logout(token:String) = post("logout",token,JSONObject()) { Unit }
    fun status(token:String) = post("status",token,JSONObject()) { it.getHeaderField("X-Reader-Inbox") }
    private fun HttpsURLConnection.field(name:String) =
        getHeaderField(name)?.takeIf { it.matches(Regex("[a-f0-9]{64}")) } ?: throw RelayError(502)
    fun alerts(token:String) = post("alerts",token,JSONObject()) {
        it.field("X-Reader-Token") to it.field("X-Reader-Arrival")
    }
    fun arrival(grant:String) = post("arrival",grant,JSONObject()) { it.field("X-Reader-Arrival") }

    fun page(token:String, view:String, query:String="", folder:String="", id:String="", snapshot:String="", offset:Int=0):Page {
        val request=JSONObject().put("view",view).put("query",query).put("folder",folder)
            .put("id",id).put("snapshot",snapshot).put("offset",offset)
        return post("page",token,request) { c ->
            if(c.contentType!="application/json" || c.contentLengthLong>MAX) throw RelayError(502)
            val data=ByteArrayOutputStream()
            c.inputStream.use { source ->
                val block=ByteArray(16384)
                while(true) {
                    val n=source.read(block)
                    if(n<0) break
                    if(data.size()+n>MAX) throw RelayError(502)
                    data.write(block,0,n)
                }
            }
            // The JNI decoder validates the wire format and runs MailCraft MIME.
            val fields=Codec.unpack(data.toByteArray(),if(view=="detail")1 else 0).iterator()
            if(!fields.hasNext()) throw RelayError(502)
            val revision=fields.next()
            val next=fields.next().toInt()
            val folders=List(fields.next().toInt()){fields.next()}
            val rows=mutableListOf<MailRow>()
            while(fields.hasNext()) {
                val row=MailRow(fields.next(),fields.next(),fields.next(),fields.next(),fields.next(),
                    fields.next(),fields.next(),fields.next(),fields.next().toLong(),fields.next().toBoolean(),
                    fields.next().toBoolean(),fields.next(),fields.next(),fields.next().toBoolean(),
                    fields.next().split('\n').filter(String::isNotBlank),fields.next())
                rows.add(row)
            }
            Page(revision,next,folders,rows)
        }
    }
}
