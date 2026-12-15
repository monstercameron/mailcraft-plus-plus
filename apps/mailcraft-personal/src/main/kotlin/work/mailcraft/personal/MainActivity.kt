// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
package work.mailcraft.personal

import android.content.ClipData
import android.content.ClipDescription
import android.content.ClipboardManager
import android.os.Bundle
import android.os.Handler
import android.os.Looper
import android.os.PersistableBundle
import android.os.SystemClock
import android.view.WindowManager
import android.view.View
import androidx.activity.ComponentActivity
import androidx.activity.compose.BackHandler
import androidx.activity.compose.setContent
import androidx.compose.foundation.layout.*
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.*
import androidx.compose.runtime.*
import androidx.compose.ui.Modifier
import androidx.compose.ui.text.input.KeyboardType
import androidx.compose.ui.text.input.PasswordVisualTransformation
import androidx.compose.ui.platform.LocalSoftwareKeyboardController
import androidx.compose.ui.unit.dp
import androidx.lifecycle.lifecycleScope
import kotlinx.coroutines.*

class MainActivity: ComponentActivity() {
    private var session by mutableStateOf("")
    private var ui by mutableStateOf(ReaderState())
    private var snapshot=""
    private var next=0
    private var previous="inbox"
    private var generation=0L
    private var lockedEpoch by mutableStateOf(0)
    private var pending:Job?=null
    private var expiry=0L

    override fun onCreate(savedInstanceState:Bundle?) {
        super.onCreate(savedInstanceState)
        window.setFlags(WindowManager.LayoutParams.FLAG_SECURE,WindowManager.LayoutParams.FLAG_SECURE)
        window.decorView.importantForAutofill=View.IMPORTANT_FOR_AUTOFILL_NO_EXCLUDE_DESCENDANTS
        window.decorView.importantForContentCapture=View.IMPORTANT_FOR_CONTENT_CAPTURE_NO_EXCLUDE_DESCENDANTS
        setContent {
            if(session.isEmpty()){
                key(lockedEpoch) { SignIn(ui.busy,ui.notice,::login) }
            } else {
                BackHandler { action("back","") }
                ReaderViews(ui,::action)
            }
        }
        lifecycleScope.launch {
            while(isActive){
                delay(10000)
                val current=session
                if(current.isEmpty()) continue
                if(SystemClock.elapsedRealtime()>=expiry){lock();continue}
                val valid=try { withContext(Dispatchers.IO){Relay.status(current)}; true }
                    catch(e:Exception){false}
                if(!valid && current==session) lock()
            }
        }
    }

    // Forget displayed data and credentials even when the OS keeps the process.
    override fun onStop() {
        lock()
        super.onStop()
    }
    private fun lock(){
        val old=session
        session=""
        generation++
        pending?.cancel()
        snapshot=""
        next=0
        lockedEpoch++
        ui=ReaderState(dark=ui.dark)
        if(old.isNotEmpty()) closeSession(old)
    }
    private fun closeSession(token:String) {
        Thread { runCatching { Relay.logout(token) } }.start()
    }
    private fun login(password:String,code:String){
        if(ui.busy || password.isEmpty()) return
        ui=ui.copy(busy=true,notice="")
        val turn=++generation
        // A lock during login must also revoke a late-issued credential.
        Thread {
            val result=runCatching { Relay.login(password,code) }
            runOnUiThread {
                if(turn!=generation || isDestroyed || isFinishing) {
                    result.getOrNull()?.let(::closeSession)
                } else {
                    result.onSuccess {
                        session=it
                        expiry=SystemClock.elapsedRealtime()+15*60*1000
                        load("inbox")
                    }.onFailure {
                        ui=ui.copy(busy=false,notice=when((it as? RelayError)?.status) {
                            401 -> "Sign-in declined. Check your password and verification code."
                            428 -> "Enter your authenticator or recovery code."
                            429 -> "Too many attempts. Try again in a minute."
                            else -> "Cannot establish a trusted connection to the relay."
                        })
                    }
                }
            }
        }.start()
    }

    private fun load(screen:String,term:String="",folderName:String="",id:String="",more:Boolean=false){
        val current=session
        if(current.isEmpty()) return
        val turn=++generation
        pending?.cancel()
        val anchor=if(more||id.isNotEmpty()) snapshot else ""
        val offset=if(more) next else 0
        val existing=ui
        ui=when {
            id.isNotEmpty() || more -> existing.copy(busy=true,notice="")
            else -> ReaderState(screen=screen,query=term,folder=folderName,dark=existing.dark,busy=true)
        }
        pending=lifecycleScope.launch {
            try {
                if(screen=="search"&&term.isNotEmpty()&&!more) delay(320)
                val page=withContext(Dispatchers.IO){
                    Relay.page(current,screen,term,folderName,id,anchor,offset)
                }
                if(turn!=generation||current!=session)return@launch
                if(id.isNotEmpty()){
                    val detail=page.rows.singleOrNull()?.takeIf{it.id==id}?:throw RelayError(502)
                    previous=existing.screen
                    ui=existing.copy(screen="detail",detail=detail,busy=false,notice="",dark=ui.dark)
                } else {
                    snapshot=page.snapshot
                    next=page.next
                    val shown=if(screen=="codes") page.rows.filter{it.code.isNotBlank()} else page.rows
                    val window=if(more) (existing.rows+shown).takeLast(120) else shown
                    ui=ui.copy(rows=window,folders=page.folders,busy=false,more=next>0)
                }
            } catch(e:CancellationException){throw e}
            catch(e:Exception) {
                if(turn!=generation||current!=session)return@launch
                when((e as? RelayError)?.status){
                    401,403 -> lock()
                    404,409 -> {
                        snapshot="";next=0
                        ui=ReaderState(dark=ui.dark,notice="Mailbox changed or unavailable. Refresh to load the latest mail.")
                    }
                    else -> ui=ui.copy(busy=false,notice="Could not read the relay. Please refresh.")
                }
            }
        }
    }
    private fun action(kind:String,value:String){
        if(session.isEmpty())return
        if(SystemClock.elapsedRealtime()>=expiry){lock();return}
        when(kind){
            "lock" -> lock()
            "theme" -> ui=ui.copy(dark=!ui.dark)
            "refresh" -> load(ui.screen,ui.query,ui.folder)
            "more" -> if(!ui.busy && ui.more)load(ui.screen,ui.query,ui.folder,more=true)
            "tab" -> load(value)
            "query" -> if(value.length<=120)load("search",term=value)
            "folder" -> load("folder",folderName=value)
            "open" -> if(!ui.busy)load("detail",id=value)
            "back" -> when(ui.screen){
                "detail" -> ui=ui.copy(screen=previous,detail=null,notice="")
                "folder" -> load("folders")
                "inbox" -> lock()
                else -> load("inbox")
            }
            "copy" -> if(value.isNotBlank()&&
                (ui.detail?.code==value || ui.rows.any{it.code==value})) {
                val cm=getSystemService(ClipboardManager::class.java) ?:return
                val label="MailCraft "+java.util.UUID.randomUUID()
                val clip=ClipData.newPlainText(label,value)
                clip.description.extras=PersistableBundle().apply{putBoolean(ClipDescription.EXTRA_IS_SENSITIVE,true)}
                runCatching{cm.setPrimaryClip(clip)}.onSuccess{
                    ui=ui.copy(notice="Code copied")
                    Handler(Looper.getMainLooper()).postDelayed({
                        runCatching { if(cm.primaryClipDescription?.label==label) cm.clearPrimaryClip() }
                    },60000)
                }.onFailure{ui=ui.copy(notice="Could not copy code")}
            }
        }
    }
}

@Composable
private fun SignIn(busy:Boolean,notice:String,submit:(String,String)->Unit){
    var pass by remember {mutableStateOf("")}
    var code by remember {mutableStateOf("")}
    val keyboard=LocalSoftwareKeyboardController.current
    MaterialTheme {
        Surface(Modifier.fillMaxSize()) {
            Column(Modifier.safeDrawingPadding().imePadding().verticalScroll(rememberScrollState()).padding(26.dp),
                    verticalArrangement=Arrangement.spacedBy(16.dp)){
                Spacer(Modifier.height(38.dp))
                Text("MailCraft++",style=MaterialTheme.typography.headlineLarge)
                Text("Private reader",style=MaterialTheme.typography.titleLarge)
                Text(BuildConfig.ORIGIN)
                OutlinedTextField(pass,{pass=it},Modifier.fillMaxWidth(),enabled=!busy,singleLine=true,
                    label={Text("Owner password")},visualTransformation=PasswordVisualTransformation(),
                    keyboardOptions=KeyboardOptions(keyboardType=KeyboardType.Password))
                OutlinedTextField(code,{code=it},Modifier.fillMaxWidth(),enabled=!busy,singleLine=true,
                    label={Text("Authenticator code if enabled")},visualTransformation=PasswordVisualTransformation(),
                    keyboardOptions=KeyboardOptions(keyboardType=KeyboardType.Password))
                if(notice.isNotEmpty()) Text(notice,color=MaterialTheme.colorScheme.error)
                Button(onClick={keyboard?.hide();submit(pass,code);pass="";code=""},enabled=!busy&&pass.isNotBlank(),
                    modifier=Modifier.fillMaxWidth().height(52.dp)){
                    Text(if(busy)"Signing in…" else "Unlock")
                }
                Text("Read-only access. Switching apps locks your mail.",style=MaterialTheme.typography.bodyMedium)
            }
        }
    }
}
