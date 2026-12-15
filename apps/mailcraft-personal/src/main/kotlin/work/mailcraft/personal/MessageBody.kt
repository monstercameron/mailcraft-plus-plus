// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
package work.mailcraft.personal

import android.content.Context
import android.content.Intent
import android.net.Uri
import androidx.compose.foundation.Image
import androidx.compose.foundation.layout.*
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.selection.SelectionContainer
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.*
import androidx.compose.runtime.*
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.ImageBitmap
import androidx.compose.ui.graphics.asImageBitmap
import androidx.compose.ui.layout.ContentScale
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.text.*
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.text.font.FontStyle
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextDecoration
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import kotlinx.coroutines.*
import okhttp3.HttpUrl
import org.json.JSONArray

private class Run(val text:String, val style:Int, val target:HttpUrl?, val picture:String?)
private class Document(val runs:List<Run>, val sources:List<String>, val memory:PictureMemory?)

private fun document(context:Context, mail:MailRow):Document {
    val array=JSONArray(mail.rich)
    val runs=List(array.length()) { index ->
        val obj=array.getJSONObject(index)
        val src=obj.optString("picture").takeIf {
            it.startsWith("inline:") || MailPictures.web(it)!=null
        }
        Run(obj.getString("text"),obj.getInt("style"),MailPictures.web(obj.optString("target")),src)
    }
    val sources=runs.mapNotNull { it.picture }.distinct()
    val memory=if(sources.isEmpty())null else PictureMemory(context,mail.id,sources)
    return Document(runs,sources,memory)
}

private fun List<Run>.styled(accent: Color, open:(HttpUrl)->Unit) = buildAnnotatedString {
    for(run in this@styled) {
        val flags=run.style
        val link=run.target
        val decorations=mutableListOf<TextDecoration>()
        if(flags and 4 != 0 || link!=null)decorations.add(TextDecoration.Underline)
        if(flags and 8 != 0)decorations.add(TextDecoration.LineThrough)
        withStyle(SpanStyle(
            color=if(link==null)Color.Unspecified else accent,
            fontWeight=if(flags and 1 != 0)FontWeight.Bold else null,
            fontStyle=if(flags and 2 != 0)FontStyle.Italic else null,
            textDecoration=if(decorations.isEmpty())null else TextDecoration.combine(decorations),
            fontFamily=if(flags and 16 != 0)FontFamily.Monospace else null,
            fontSize=if(flags and 32 != 0)19.sp else 15.sp
        )){
            if(link==null)append(run.text)
            else withLink(LinkAnnotation.Clickable("external",linkInteractionListener={open(link)})) { append(run.text) }
        }
    }
}

@Composable
internal fun MessageBody(detail:MailRow, fetch:suspend (String)->ByteArray? = MailPictures::fetch) {
    val context=LocalContext.current
    val plain=detail.body.ifBlank {detail.preview.ifBlank {"(No message content)"}}
    val doc by produceState<Document?>(null,detail) {
        if(detail.rich.isNotEmpty()) value=withContext(Dispatchers.IO) {
            runCatching { document(context.applicationContext,detail) }.getOrNull()
        }
    }
    val style=MaterialTheme.typography.bodyMedium.copy(color=MaterialTheme.colorScheme.onSurface,fontSize=15.sp,lineHeight=23.sp)
    val current=doc
    if(current==null) {
        SelectionContainer {
            Text(plain,style=style,modifier=Modifier.fillMaxWidth().padding(horizontal=14.dp,vertical=16.dp))
        }
        return
    }
    key(current) {
        var destination by remember {mutableStateOf<HttpUrl?>(null)}
        val memory=current.memory
        var choice by remember {mutableStateOf(memory?.choice() ?: PictureChoice.Ask)}
        var saved by remember {mutableStateOf(true)}
        val shown=choice==PictureChoice.Once || choice==PictureChoice.Allow
        val images=remember(shown){ mutableStateMapOf<String,ImageBitmap?>() }
        if(memory!=null) {
            ImageControl(choice,current.sources.any{!it.startsWith("inline:")},saved) {
                choice=it
                saved=memory.set(it)
            }
        }
        // The sole loading path runs only after message-specific consent. Limit
        // work to one request at a time and discard results on leaving the view.
        val active = LocalPageActive.current
        LaunchedEffect(shown,active) {
            if(!shown || !active)return@LaunchedEffect
            var remaining=6*1024*1024
            for(source in current.sources){
                ensureActive()
                images[source]=try {
                    withContext(Dispatchers.IO) {
                        if(remaining<=0)return@withContext null
                        val bytes=fetch(source) ?:return@withContext null
                        remaining-=bytes.size
                        ensureActive()
                        if(remaining<0)null else MailPictures.decode(bytes)?.asImageBitmap()
                    }
                }catch(e:CancellationException){throw e}
                catch(_:Exception){null}
            }
        }

        Column(Modifier.fillMaxWidth().padding(horizontal=14.dp,vertical=14.dp)) {
            val accent=MaterialTheme.colorScheme.primary
            var start=0
            for(i in 0..current.runs.size){
                val image=current.runs.getOrNull(i)
                if(image!=null && image.picture==null)continue
                if(i>start){
                    val text=remember(start,i,accent) {
                        current.runs.subList(start,i).styled(accent){destination=it}
                    }
                    SelectionContainer {Text(text,style=style,modifier=Modifier.fillMaxWidth())}
                }
                start=i+1
                val source=image?.picture ?:continue
                val bitmap=images[source]
                if(shown && bitmap!=null) {
                    Image(bitmap,image.text.ifBlank{"Email image"},contentScale=ContentScale.Fit,
                        modifier=Modifier.fillMaxWidth().heightIn(max=440.dp).padding(vertical=6.dp))
                } else {
                    val label=when {
                        !shown -> image.text.ifBlank{"Image hidden"}
                        !images.containsKey(source) -> "Loading image…"
                        else -> image.text.ifBlank{"Image unavailable"}
                    }
                    Text(label,style=MaterialTheme.typography.bodySmall,
                        color=MaterialTheme.colorScheme.onSurfaceVariant,modifier=Modifier.padding(vertical=6.dp))
                }
            }
        }
        if(active) destination?.let { target ->
            AlertDialog(onDismissRequest={destination=null},
                title={Text("Open external link?")},
                text={Column(Modifier.verticalScroll(rememberScrollState())){
                    Text(target.host,style=MaterialTheme.typography.titleMedium)
                    Spacer(Modifier.height(8.dp))
                    SelectionContainer {Text(target.toString())}
                }},
                confirmButton={TextButton(onClick={
                    destination=null
                    runCatching {context.startActivity(Intent(Intent.ACTION_VIEW,Uri.parse(target.toString()))
                        .addCategory(Intent.CATEGORY_BROWSABLE))}
                }){Text("Open link")}},
                dismissButton={TextButton(onClick={destination=null}){Text("Cancel")}})
        }
    }
}

@Composable
private fun ImageControl(choice:PictureChoice,remote:Boolean,saved:Boolean,choose:(PictureChoice)->Unit) {
    var options by remember {mutableStateOf(false)}
    val shown=choice==PictureChoice.Once || choice==PictureChoice.Allow
    val warning=if(remote)"Loading images can reveal your IP address and when you opened this email."
        else "These images are embedded in this email."
    Surface(shape=RoundedCornerShape(10.dp),color=MaterialTheme.colorScheme.surfaceVariant,
        modifier=Modifier.fillMaxWidth().padding(start=14.dp,end=14.dp,top=12.dp)){
        Column(Modifier.padding(start=14.dp,end=14.dp,top=12.dp,bottom=2.dp)) {
            Text(when(choice){
                PictureChoice.Ask -> "Images hidden"
                PictureChoice.Once -> "Showing images once"
                PictureChoice.Allow -> "Images allowed for this email"
                PictureChoice.Block -> "Images blocked for this email"
            },style=MaterialTheme.typography.titleSmall)
            if(choice==PictureChoice.Ask)Text(warning,style=MaterialTheme.typography.bodySmall)
            if(!saved)Text("Could not remember this choice on this phone.",style=MaterialTheme.typography.bodySmall)
            Row(Modifier.fillMaxWidth(),horizontalArrangement=Arrangement.End) {
                TextButton(onClick={options=true}){Text("Image settings")}
                if(choice==PictureChoice.Ask)TextButton(onClick={choose(PictureChoice.Once)}){Text("Show once")}
                if(shown)TextButton(onClick={choose(PictureChoice.Block)}){Text("Hide images")}
            }
        }
    }
    if(options) {
        fun set(value:PictureChoice){options=false;choose(value)}
        AlertDialog(onDismissRequest={options=false},title={Text("Images for this email")},
            text={Column(Modifier.verticalScroll(rememberScrollState())){
                Text(warning)
                Spacer(Modifier.height(8.dp))
                TextButton(onClick={set(PictureChoice.Once)}){Text("Show once")}
                TextButton(onClick={set(PictureChoice.Allow)}){Text("Always show for this email")}
                TextButton(onClick={set(PictureChoice.Block)}){Text("Keep blocked")}
                TextButton(onClick={set(PictureChoice.Ask)}){Text("Ask every time")}
            }},confirmButton={TextButton(onClick={options=false}){Text("Cancel")}})
    }
}
