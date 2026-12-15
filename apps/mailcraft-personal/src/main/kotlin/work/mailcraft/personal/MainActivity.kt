// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
package work.mailcraft.personal

import android.Manifest
import android.content.Intent
import android.net.Uri
import android.provider.Settings
import androidx.activity.result.contract.ActivityResultContracts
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
import android.view.WindowInsetsController
import androidx.compose.ui.platform.LocalConfiguration
import androidx.compose.ui.Alignment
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
    private var watcher:Job?=null
    private var appearanceDialog by mutableStateOf(false)
    private var alertDialog by mutableStateOf(false)
    private var changingAlerts by mutableStateOf(false)
    private val permission=registerForActivityResult(ActivityResultContracts.RequestPermission()) { allowed ->
        if(allowed && session.isNotEmpty() && MailAlerts.permitted(this)) changeAlerts(true)
        else if(session.isNotEmpty()) ui=ui.copy(notice="Notifications are off. Allow them in Android settings.")
    }

    private fun toggleAlerts(){
        alertDialog=false
        if(MailAlerts.enabled(this)) changeAlerts(false)
        else if(MailAlerts.permitted(this)) changeAlerts(true)
        else if(getPreferences(MODE_PRIVATE).getBoolean("asked",false) &&
                !shouldShowRequestPermissionRationale(Manifest.permission.POST_NOTIFICATIONS)){
            runCatching { startActivity(Intent(Settings.ACTION_APPLICATION_DETAILS_SETTINGS,Uri.parse("package:"+packageName))) }
        } else {
            getPreferences(MODE_PRIVATE).edit().putBoolean("asked",true).apply()
            permission.launch(Manifest.permission.POST_NOTIFICATIONS)
        }
    }
    private fun changeAlerts(enabled:Boolean){
        if(changingAlerts || session.isEmpty())return
        changingAlerts=true
        val current=session
        lifecycleScope.launch {
            try {
                withContext(Dispatchers.IO) {
                    if(enabled)MailAlerts.enable(applicationContext,current)
                    else MailAlerts.disable(applicationContext)
                }
                if(current==session) ui=ui.copy(notice=if(enabled)"Mail alerts on" else "Mail alerts off")
            } catch(e:Exception){
                if(current==session)ui=ui.copy(notice=when((e as? RelayError)?.status){
                    503 -> "Gmail sync is paused. Reconnect Gmail and try again."
                    429 -> "Remove an old device in Security and try again."
                    else -> "Could not change alerts. Check notifications and try again."
                })
            } finally {changingAlerts=false}
        }
    }

    override fun onCreate(savedInstanceState:Bundle?) {
        super.onCreate(savedInstanceState)
        window.setFlags(WindowManager.LayoutParams.FLAG_SECURE,WindowManager.LayoutParams.FLAG_SECURE)
        window.decorView.importantForAutofill=View.IMPORTANT_FOR_AUTOFILL_NO_EXCLUDE_DESCENDANTS
        window.decorView.importantForContentCapture=View.IMPORTANT_FOR_CONTENT_CAPTURE_NO_EXCLUDE_DESCENDANTS
        val initialMode = Appearance.load(this)
        setContent {
            var mode by remember { mutableStateOf(initialMode) }
            val dark = mode.isDark()
            // Android can reset the system bars on a configuration change even
            // when the user pinned the same palette. Reapply both icon styles.
            LaunchedEffect(dark, LocalConfiguration.current.uiMode) {
                val mask = WindowInsetsController.APPEARANCE_LIGHT_STATUS_BARS or
                    WindowInsetsController.APPEARANCE_LIGHT_NAVIGATION_BARS
                window.insetsController?.setSystemBarsAppearance(if (dark) 0 else mask, mask)
            }
            ReaderTheme(mode) {
                if (session.isEmpty()) {
                    key(lockedEpoch) { SignIn(ui.busy, ui.notice, ::login) { appearanceDialog = true } }
                } else {
                    BackHandler { action("back", "") }
                    ReaderViews(ui.copy(alerts = MailAlerts.enabled(this)), ::action)
                    if (alertDialog) {
                        val enabled = MailAlerts.enabled(this)
                        AlertDialog(onDismissRequest={alertDialog=false},
                            title={Text("Background mail alerts")},
                            text={Text(if(enabled)"Android checks for new mail about every 15 minutes when online and battery allows. Your inbox stays locked. Alerts hide senders and message text."
                                else "Get a private notification when mail arrives. Android batches checks about every 15 minutes and can delay them to save battery. Your inbox stays locked.")},
                            confirmButton={TextButton(onClick=::toggleAlerts){Text(if(enabled)"Turn off" else "Enable alerts")}},
                            dismissButton={TextButton(onClick={alertDialog=false}){Text("Cancel")}})
                    }
                }
                if (appearanceDialog) {
                    AppearancePicker(
                        onSelect = {
                            mode = it
                            it.save(this)
                            appearanceDialog = false
                        },
                        dismiss = { appearanceDialog = false },
                    )
                }
            }
        }
    }

    // Reuse the existing foreground session check. No timer runs while locked.
    private fun watch(current:String){
        watcher?.cancel()
        watcher=lifecycleScope.launch {
            var revision:String?=null
            while(isActive && current==session){
                if(SystemClock.elapsedRealtime()>=expiry){lock();return@launch}
                val updated=try { withContext(Dispatchers.IO){Relay.status(current)} }
                    catch(e:CancellationException){throw e}
                    catch(_:Exception){if(current==session)lock();return@launch}
                if(current!=session)return@launch
                if(updated!=null && !ui.busy){
                    if(revision!=null && updated!=revision && ui.screen=="inbox" && ui.rows.size<=30)load("inbox")
                    revision=updated
                } else if(revision==null) revision=updated
                delay(10000)
            }
        }
    }

    // Forget displayed data and credentials even when the OS keeps the process.
    override fun onStop() {
        lock()
        super.onStop()
    }
    private fun lock(){
        watcher?.cancel()
        watcher=null
        appearanceDialog=false
        alertDialog=false
        val old=session
        session=""
        generation++
        pending?.cancel()
        snapshot=""
        next=0
        lockedEpoch++
        ui=ReaderState()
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
                        watch(it)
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
            else -> ReaderState(screen=screen,query=term,folder=folderName,busy=true)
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
                    ui=existing.copy(screen="detail",detail=detail,busy=false,notice="")
                } else {
                    if(screen=="inbox" && !more && MailAlerts.enabled(this@MainActivity)) {
                        lifecycleScope.launch {
                            runCatching { withContext(Dispatchers.IO){MailAlerts.checkMail(applicationContext,true)} }
                            if(current==session)ui=ui.copy(alerts=MailAlerts.enabled(applicationContext))
                        }
                    }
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
                        ui=ReaderState(notice="Mailbox changed or unavailable. Refresh to load the latest mail.")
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
            "alerts" -> if(!changingAlerts)alertDialog=true
            "lock" -> lock()
            "theme" -> appearanceDialog=true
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
private fun SignIn(busy:Boolean,notice:String,submit:(String,String)->Unit,appearance:()->Unit){
    var pass by remember {mutableStateOf("")}
    var code by remember {mutableStateOf("")}
    val keyboard=LocalSoftwareKeyboardController.current
    Surface(Modifier.fillMaxSize()) {
        Column(Modifier.safeDrawingPadding().imePadding().verticalScroll(rememberScrollState()).padding(26.dp),
                verticalArrangement=Arrangement.spacedBy(16.dp)){
            Row(Modifier.fillMaxWidth(), verticalAlignment = Alignment.CenterVertically) {
                Text("MailCraft++", Modifier.weight(1f), style = MaterialTheme.typography.headlineLarge)
                AppearanceButton(appearance)
            }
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
