// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
package work.mailcraft.personal

import android.Manifest
import android.app.*
import android.app.job.*
import android.content.ComponentName
import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager
import android.security.keystore.KeyGenParameterSpec
import android.security.keystore.KeyProperties
import android.util.Base64
import java.security.KeyStore
import javax.crypto.Cipher
import javax.crypto.KeyGenerator
import javax.crypto.SecretKey
import javax.crypto.spec.GCMParameterSpec
import kotlinx.coroutines.*

internal object MailAlerts {
    const val JOB=7041
    private const val CHANNEL="mail_arrivals"
    private const val ALIAS="mail_alerts_v1"
    private const val RECORD="subscription"
    private fun prefs(c:Context)=c.getSharedPreferences("alerts",Context.MODE_PRIVATE)
    fun enabled(c:Context)=prefs(c).contains(RECORD)
    private fun manager(c:Context)=requireNotNull(c.getSystemService(NotificationManager::class.java))
    private fun scheduler(c:Context)=requireNotNull(c.getSystemService(JobScheduler::class.java))

    fun permitted(c:Context):Boolean {
        val nm=manager(c)
        return c.checkSelfPermission(Manifest.permission.POST_NOTIFICATIONS)==PackageManager.PERMISSION_GRANTED &&
            nm.areNotificationsEnabled() && nm.getNotificationChannel(CHANNEL)?.importance!=NotificationManager.IMPORTANCE_NONE
    }

    // Only a revocable notification grant and an opaque watermark survive lock.
    private fun key():SecretKey {
        val ks=KeyStore.getInstance("AndroidKeyStore").apply { load(null) }
        return ks.getKey(ALIAS,null) as? SecretKey ?: KeyGenerator.getInstance("AES","AndroidKeyStore").run {
            init(KeyGenParameterSpec.Builder(ALIAS,KeyProperties.PURPOSE_ENCRYPT or KeyProperties.PURPOSE_DECRYPT)
                .setKeySize(256).setBlockModes(KeyProperties.BLOCK_MODE_GCM)
                .setEncryptionPaddings(KeyProperties.ENCRYPTION_PADDING_NONE).build())
            generateKey()
        }
    }
    private fun save(c:Context,grant:String,mark:String) {
        val cipher=Cipher.getInstance("AES/GCM/NoPadding")
        cipher.init(Cipher.ENCRYPT_MODE,key())
        cipher.updateAAD(BuildConfig.ORIGIN.toByteArray())
        val data=cipher.iv+cipher.doFinal((grant+mark).toByteArray())
        check(prefs(c).edit().putString(RECORD,Base64.encodeToString(data,Base64.NO_WRAP)).commit())
    }
    private fun read(raw:String):Pair<String,String> {
        val data=Base64.decode(raw,Base64.NO_WRAP)
        val cipher=Cipher.getInstance("AES/GCM/NoPadding")
        cipher.init(Cipher.DECRYPT_MODE,key(),GCMParameterSpec(128,data,0,12))
        cipher.updateAAD(BuildConfig.ORIGIN.toByteArray())
        val value=String(cipher.doFinal(data,12,data.size-12))
        check(value.length==128)
        return value.take(64) to value.drop(64)
    }
    fun enable(c:Context,reader:String) {
        manager(c).createNotificationChannel(NotificationChannel(CHANNEL,"New mail",NotificationManager.IMPORTANCE_DEFAULT))
        check(permitted(c))
        val (grant,mark)=Relay.alerts(reader)
        try {
            synchronized(this) {
                check(!enabled(c))
                save(c,grant,mark)
                val job=JobInfo.Builder(JOB,ComponentName(c,MailAlertJob::class.java))
                    .setRequiredNetworkType(JobInfo.NETWORK_TYPE_ANY)
                    .setRequiresBatteryNotLow(true)
                    .setPeriodic(15*60_000L,5*60_000L)
                    .setPersisted(true).build()
                try { check(scheduler(c).schedule(job)==JobScheduler.RESULT_SUCCESS) }
                catch(e:Exception){clear(c);throw e}
            }
        } catch(e:Exception) {
            runCatching { Relay.logout(grant) }
            throw e
        }
    }
    private fun clear(c:Context) {
        prefs(c).edit().remove(RECORD).commit()
        scheduler(c).cancel(JOB)
        manager(c).cancel(JOB)
    }
    fun disable(c:Context) {
        val raw=synchronized(this) {
            val value=prefs(c).getString(RECORD,null)
            clear(c)
            value
        }
        if(raw!=null) runCatching { Relay.logout(read(raw).first) }
    }
    private fun notify(c:Context,expired:Boolean) {
        if(!permitted(c))return
        val launch=PendingIntent.getActivity(c,0,
            Intent(c,MainActivity::class.java).addFlags(Intent.FLAG_ACTIVITY_CLEAR_TOP or Intent.FLAG_ACTIVITY_SINGLE_TOP),
            PendingIntent.FLAG_IMMUTABLE or PendingIntent.FLAG_UPDATE_CURRENT)
        val n=Notification.Builder(c,CHANNEL).setSmallIcon(R.drawable.ic_new_mail)
            .setContentTitle(if(expired)"Mail alerts paused" else "New mail")
            .setContentText(if(expired)"Unlock MailCraft++ and tap the bell to reconnect." else "Open MailCraft++ to read your mail.")
            .setCategory(Notification.CATEGORY_EMAIL).setVisibility(Notification.VISIBILITY_PRIVATE)
            .setAutoCancel(true).setContentIntent(launch).build()
        manager(c).notify(JOB,n)
    }

    // Compare the saved ciphertext again after I/O. A disabled or replaced job
    // must never revive itself or post a late notification.
    suspend fun checkMail(c:Context,foreground:Boolean=false,fetch:(String)->String=Relay::arrival) {
        val raw=prefs(c).getString(RECORD,null) ?:return
        if(!permitted(c)){disable(c);return}
        val (grant,old)=try { read(raw) } catch(e:Exception) {
            synchronized(this){if(raw==prefs(c).getString(RECORD,null)){clear(c);notify(c,true)}}
            return
        }
        val next=try { fetch(grant) } catch(e:RelayError) {
            if(e.status!=401 && e.status!=403) return
            null
        }
        val job=currentCoroutineContext()
        synchronized(this) {
            job.ensureActive()
            if(raw!=prefs(c).getString(RECORD,null))return
            if(next==null){clear(c);notify(c,true);return}
            if(foreground)manager(c).cancel(JOB)
            if(old==next)return
            if(!foreground && old.take(32)==next.take(32))notify(c,false)
            save(c,grant,next)
        }
    }
}

class MailAlertJob:JobService() {
    private val scope=CoroutineScope(SupervisorJob()+Dispatchers.Main.immediate)
    private var active:Job?=null
    override fun onStartJob(params:JobParameters):Boolean {
        active?.cancel()
        active=scope.launch {
            try { withContext(Dispatchers.IO){MailAlerts.checkMail(applicationContext)} }
            catch(e:CancellationException){throw e}
            catch(_:Exception){ /* Keep the cursor. Retry at the next OS window. */ }
            if(isActive)jobFinished(params,false)
        }
        return true
    }
    override fun onStopJob(params:JobParameters):Boolean {
        active?.cancel()
        return false
    }
    override fun onDestroy(){scope.cancel();super.onDestroy()}
}
