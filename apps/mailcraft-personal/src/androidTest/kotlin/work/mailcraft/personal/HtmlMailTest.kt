// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
package work.mailcraft.personal

import android.content.Intent
import android.graphics.Bitmap
import android.util.Base64
import androidx.activity.compose.setContent
import androidx.compose.material3.Surface
import androidx.compose.runtime.key
import androidx.test.ext.junit.runners.AndroidJUnit4
import androidx.test.platform.app.InstrumentationRegistry
import androidx.test.uiautomator.*
import java.io.ByteArrayOutputStream
import java.net.InetAddress
import java.util.concurrent.atomic.AtomicInteger
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.ResponseBody.Companion.toResponseBody
import org.json.JSONArray
import org.json.JSONObject
import org.junit.Assert.*
import org.junit.Test
import org.junit.runner.RunWith

@RunWith(AndroidJUnit4::class)
class HtmlMailTest {
    private val inst=InstrumentationRegistry.getInstrumentation()
    private val context=inst.targetContext
    private val device=UiDevice.getInstance(inst)
    private fun show(s:BySelector)=device.wait(Until.findObject(s),10000L)?:throw AssertionError("Missing $s")

    private fun mail(id:String,source:String):MailRow {
        val html="""<h2>Workshop</h2><p><b>Starts at noon</b></p><img src="$source" alt="Summer poster">
            <img width="1" height="1" src="https://example.org/tracker">
            <script>Never display this</script>"""
        val raw="Content-Type: text/html; charset=utf-8\r\n\r\n"+html
        val row=JSONObject("""{"id":"$id","sender":"Test","email":"news@example.org","subject":"Example","preview":"Preview","summary":"","folder":"Inbox","date":100,"important":false,"read":false,"due":"","excluded":false,"categories":[]}""")
        row.put("raw",Base64.encodeToString(raw.toByteArray(),Base64.NO_WRAP))
        val data=JSONObject().put("snapshot","a".repeat(64)).put("next",0).put("folders",JSONArray())
            .put("rows",JSONArray().put(row)).toString().toByteArray()
        assertEquals("",Codec.unpack(data,0).last())
        val rich=Codec.unpack(data,1).last()
        assertTrue(rich.contains("Workshop"))
        assertTrue("Missing image reference",rich.contains(source))
        assertFalse(rich.contains("tracker") || rich.contains("Never display"))
        return MailRow(id,"Test","news@example.org","Example","Preview","Plain","","Inbox",100,false,false,"","",false,emptyList(),rich)
    }

    private fun png(size:Int):ByteArray {
        val bitmap=Bitmap.createBitmap(size,size,Bitmap.Config.ARGB_8888)
        val out=ByteArrayOutputStream()
        bitmap.compress(Bitmap.CompressFormat.PNG,100,out)
        bitmap.recycle()
        return out.toByteArray()
    }

    @Test fun picturesRequireConsentPerMessage(){
        val first="1".repeat(64)
        val second="2".repeat(64)
        val src="https://example.org/poster.png"
        val a=mail(first,src)
        val b=mail(second,src)
        val pixels=png(20)
        for(id in listOf(first,second))PictureMemory(context,id,listOf(src)).set(PictureChoice.Ask)
        val count=AtomicInteger()
        val activity=inst.startActivitySync(Intent(context,MainActivity::class.java).addFlags(
            Intent.FLAG_ACTIVITY_NEW_TASK or Intent.FLAG_ACTIVITY_CLEAR_TASK)) as MainActivity
        var turn=0
        fun render(message:MailRow) {
            val n=++turn
            inst.runOnMainSync {
                activity.setContent {
                    ReaderTheme(Appearance.Light) { Surface { androidx.compose.foundation.layout.Column { key(n) {
                        MessageBody(message) { url ->
                            assertEquals(src,url)
                            count.incrementAndGet()
                            pixels
                        }
                    } } } }
                }
            }
            inst.waitForIdleSync()
            show(By.textContains("Workshop"))
        }
        try {
            render(a)
            show(By.text("Images hidden"))
            assertEquals(0,count.get())
            show(By.text("Show once")).click()
            show(By.desc("Summer poster"))
            assertEquals(1,count.get())
            render(a)
            show(By.text("Images hidden"))
            assertEquals(1,count.get())
            show(By.text("Image settings")).click()
            show(By.text("Always show for this email")).click()
            show(By.desc("Summer poster"))
            assertEquals(2,count.get())
            render(b)
            show(By.text("Images hidden"))
            assertEquals(2,count.get())
            show(By.text("Image settings")).click()
            show(By.text("Keep blocked")).click()
            show(By.text("Images blocked for this email"))
            render(a)
            show(By.desc("Summer poster"))
            assertEquals(3,count.get())
            show(By.text("Hide images")).click()
            show(By.text("Images blocked for this email"))
            render(b)
            show(By.text("Images blocked for this email"))
            assertEquals(3,count.get())
            show(By.text("Image settings")).click()
            show(By.text("Ask every time")).click()
            show(By.text("Images hidden"))
            assertEquals(PictureChoice.Ask,PictureMemory(context,second,listOf(src)).choice())
            assertEquals(PictureChoice.Block,PictureMemory(context,first,listOf(src)).choice())
            assertEquals(PictureChoice.Ask,PictureMemory(context,first,listOf(src+"?different")).choice())
        } finally {
            inst.runOnMainSync { activity.finish() }
            for(id in listOf(first,second))PictureMemory(context,id,listOf(src)).set(PictureChoice.Ask)
        }
    }

    @Test fun leavingOrHidingCancelsLoading(){
        val id="3".repeat(64)
        val source="https://example.org/slow.png"
        val memory=PictureMemory(context,id,listOf(source))
        memory.set(PictureChoice.Ask)
        val message=mail(id,source)
        val activity=inst.startActivitySync(Intent(context,MainActivity::class.java).addFlags(
            Intent.FLAG_ACTIVITY_NEW_TASK or Intent.FLAG_ACTIVITY_CLEAR_TASK)) as MainActivity
        val started=AtomicInteger()
        val cancelled=AtomicInteger()
        try {
            inst.runOnMainSync {
                activity.setContent {
                    ReaderTheme(Appearance.Light) {
                        androidx.compose.foundation.layout.Column {
                            MessageBody(message){
                                started.incrementAndGet()
                                try {kotlinx.coroutines.awaitCancellation()} finally {cancelled.incrementAndGet()}
                            }
                        }
                    }
                }
            }
            show(By.text("Show once")).click()
            show(By.textContains("Loading image"))
            show(By.text("Hide images")).click()
            show(By.text("Images blocked for this email"))
            assertEquals(1,cancelled.get())
            show(By.text("Image settings")).click()
            show(By.text("Show once")).click()
            show(By.textContains("Loading image"))
            inst.runOnMainSync { activity.setContent { Surface {} } }
            device.wait(Until.gone(By.textContains("Loading image")),5000)
            assertEquals(2,started.get())
            assertEquals(2,cancelled.get())
        } finally {
            inst.runOnMainSync { activity.finish() }
            memory.set(PictureChoice.Ask)
        }
    }

    @Test fun responseLimits(){
        fun response(code:Int,type:String,payload:ByteArray)=okhttp3.Response.Builder()
            .protocol(okhttp3.Protocol.HTTP_1_1).code(code).message("fixture")
            .request(okhttp3.Request.Builder().url("https://example.org/").build())
            .body(payload.toResponseBody(type.toMediaType())).build().use {MailPictures.readResponse(it)}
        val pixels=png(32)
        assertArrayEquals(pixels,response(200,"image/png",pixels))
        assertNull(response(302,"image/png",pixels))
        assertNull(response(200,"image/svg+xml",pixels))
        assertNull(response(200,"text/html",pixels))
        assertNull(response(200,"image/png",ByteArray(2*1024*1024+1)))
    }

    @Test fun denyLocalAddressesAndUnsafeImageTypes(){
        for(host in listOf("127.0.0.1","::1","0.0.0.0","10.1.2.3","169.254.169.254","192.168.0.1","100.64.0.1",
            "172.18.0.4","fd00::1","fe80::123","::ffff:127.0.0.1","2002:7f00:1::1","192.0.2.1","224.0.0.1")){
            assertFalse(host,MailPictures.publicAddress(InetAddress.getByName(host)))
        }
        assertTrue(MailPictures.publicAddress(InetAddress.getByName("8.8.8.8")))
        for(url in listOf("http://example.org/i","https://user:secret@example.org/i","https://127.0.0.1",
            "https://[::1]/","https://2130706433/","https://test.local","https://example.org:8080",
            "https://localhost/","file:///local","content://other","javascript:alert(1)","data:text/html,test")){
            assertNull(url,MailPictures.web(url))
        }
        assertNotNull(MailPictures.web("https://example.org/image?q=v"))
        assertNull(MailPictures.decode("<svg></svg>     ".toByteArray()))
        assertNull(MailPictures.decode(png(1)))
        assertNull(MailPictures.decode(ByteArray(2*1024*1024+1)))
        assertNotNull(MailPictures.decode(png(24)))
    }
}
