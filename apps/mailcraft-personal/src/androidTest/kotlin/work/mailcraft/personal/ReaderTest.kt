// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
package work.mailcraft.personal

import android.content.ClipDescription
import android.content.ClipboardManager
import android.content.Intent
import android.content.Context
import android.security.NetworkSecurityPolicy
import androidx.test.ext.junit.runners.AndroidJUnit4
import androidx.test.platform.app.InstrumentationRegistry
import androidx.test.uiautomator.*
import org.junit.Assert.*
import org.junit.Test
import org.junit.runner.RunWith

@RunWith(AndroidJUnit4::class)
class ReaderTest {
    private val inst=InstrumentationRegistry.getInstrumentation()
    private val device=UiDevice.getInstance(inst)
    private val context=inst.targetContext
    private val fixture="sample-only-reader-fixture"
    private fun show(selector:BySelector):UiObject2 =
        device.wait(Until.findObject(selector),10000L) ?: throw AssertionError("Missing $selector")
    @org.junit.Before fun freshDevice() {
        PhoneKey.forget(context)
        context.getSharedPreferences("reader_device",Context.MODE_PRIVATE).edit().clear().commit()
    }

    private fun enableLock(){
        show(By.text("Lock off")).click()
        show(By.text("Lock on exit")).click()
        show(By.text("Lock now").enabled(true))
        show(By.text("Done").enabled(true)).click()
        show(By.text("Lock on"))
    }

    private fun start(): MainActivity {
        val activity=inst.startActivitySync(Intent(context,MainActivity::class.java).addFlags(
            Intent.FLAG_ACTIVITY_NEW_TASK or Intent.FLAG_ACTIVITY_CLEAR_TASK)) as MainActivity
        inst.waitForIdleSync()
        show(By.text("Unlock"))
        return activity
    }
    private fun signIn() {
        show(By.clazz("android.widget.EditText")).text=fixture
        show(By.text("Unlock").enabled(true)).click()
        show(By.text("MailCraft++"))
        show(By.descContains("Revised vendor quote"))
    }

    @Test fun appearanceFollowsSystemAndRemembersOverrides(){
        val originalNight = device.executeShellCommand("cmd uimode night")
            .substringAfter("Night mode: ").trim()
        val originalMode = Appearance.load(context)
        fun night(value:String) {
            device.executeShellCommand("cmd uimode night $value")
            inst.waitForIdleSync()
        }
        try {
            night("no")
            Appearance.System.save(context)
            start()
            show(By.desc("Appearance, System default, Light")).click()
            show(By.text("Currently Light"))
            show(By.text("Dark")).click()
            show(By.desc("Appearance, Dark"))
            assertEquals(Appearance.Dark,Appearance.load(context))
            val activity=start()
            fun assertBars(light:Boolean) {
                inst.waitForIdleSync()
                var flags=0
                inst.runOnMainSync { flags=activity.window.insetsController!!.systemBarsAppearance }
                val mask=android.view.WindowInsetsController.APPEARANCE_LIGHT_STATUS_BARS or
                    android.view.WindowInsetsController.APPEARANCE_LIGHT_NAVIGATION_BARS
                assertEquals("System bar contrast",if(light) mask else 0,flags and mask)
            }
            show(By.desc("Appearance, Dark"))
            assertBars(false)
            signIn()
            show(By.desc("Appearance, Dark")).click()
            show(By.text("System default")).click()
            show(By.desc("Appearance, System default, Light"))
            assertBars(true)
            night("yes")
            show(By.desc("Appearance, System default, Dark"))
            assertBars(false)
            show(By.descContains("Revised vendor quote"))
            show(By.desc("Folders")).click()
            show(By.text("Appearance")).click()
            show(By.text("Currently Dark"))
            show(By.text("Light")).click()
            show(By.desc("Appearance, Light"))
            night("no")
            night("yes")
            show(By.desc("Appearance, Light"))
            assertBars(true)
            show(By.text("Lock off")).click()
            show(By.text("Sign out")).click()
            show(By.text("Unlock"))
            show(By.desc("Appearance, Light"))
            start()
            show(By.desc("Appearance, Light")).click()
            show(By.text("System default")).click()
            show(By.desc("Appearance, System default, Dark"))
            night("no")
            show(By.desc("Appearance, System default, Light"))
            assertEquals(Appearance.System,Appearance.load(context))
        } finally {
            originalMode.save(context)
            if(originalNight in listOf("no","yes","auto"))night(originalNight)
        }
    }

    @Test fun navigationKeysIgnoreRefreshAndTyping(){
        val inbox=ReaderState()
        assertEquals(inbox.pageKey(),inbox.copy(busy=true,notice="Refreshing").pageKey())
        assertEquals(inbox.pageKey(),inbox.copy(screen="unread").pageKey())
        assertNotEquals(inbox.pageKey(true),inbox.copy(screen="important").pageKey(true))
        val search=inbox.copy(screen="search")
        assertEquals(search.pageKey(),search.copy(query="Travel").pageKey())
        assertEquals(1,inbox.copy(screen="folder",folder="Work").pageKey().depth)
        assertEquals(2,inbox.copy(screen="detail").pageKey().depth)
        assertEquals(listOf(0,1,2,3),listOf("inbox","codes","search","folders").map(::tabIndex))
    }

    @Test fun backRestoresScrolledInbox(){
        start()
        signIn()
        val w=device.displayWidth
        val h=device.displayHeight
        device.swipe(w/2,h*3/4,w/2,h/4,35)
        device.waitForIdle()
        val row=device.findObjects(By.descContains("Workshop notes ")).first {
            it.visibleCenter.y in h/3..(2*h/3)
        }
        val summary=row.contentDescription
        val y=row.visibleCenter.y
        row.click()
        show(By.textContains("Outline for the next session"))
        show(By.desc("Back")).click()
        show(By.desc(summary))
        device.waitForIdle()
        assertEquals("Back should restore the same row and offset",y.toDouble(),show(By.desc(summary)).visibleCenter.y.toDouble(),6.0)
        show(By.text("Unread")).click()
        show(By.text("3 unread"))
        show(By.text("All")).click()
        show(By.desc(summary))
        device.waitForIdle()
        assertEquals(y.toDouble(),show(By.desc(summary)).visibleCenter.y.toDouble(),6.0)
    }

    @Test fun readPrioritySearchAndLock(){
        start()
        signIn()
        show(By.text("Important")).click()
        show(By.text("1 important"))
        device.waitForIdle()
        show(By.descContains("Revised vendor quote")).click()
        show(By.text("SUMMARY"))
        show(By.textContains("Confirm the budget"))
        show(By.textContains("Please review the revised invoice"))
        show(By.desc("Back")).click()
        show(By.desc("Search")).click()
        show(By.clazz("android.widget.EditText")).text="Travel receipt"
        show(By.descContains("Travel receipt")).click()
        show(By.textContains("Flight confirmation"))
        show(By.desc("Back")).click()
        show(By.desc("Folders")).click()
        show(By.text("PRIVATE FOLDERS"))
        show(By.text("Travel")).click()
        show(By.descContains("Travel receipt"))
        enableLock()
        show(By.text("Lock on")).click()
        show(By.text("Lock now")).click()
        show(By.text("Unlock"))
        assertFalse(device.hasObject(By.descContains("Travel receipt")))
    }

    @Test fun codeCopyAndBackground(){
        start()
        signIn()
        show(By.desc("Codes")).click()
        show(By.text("1 recent code"))
        show(By.descContains("Copy verification code for ")).click()
        show(By.text("Code copied"))
        val cm=context.getSystemService(ClipboardManager::class.java)
        assertTrue(cm?.primaryClipDescription?.extras?.getBoolean(ClipDescription.EXTRA_IS_SENSITIVE)==true)
        assertTrue(cm?.primaryClip?.getItemAt(0)?.text?.toString()=="003971")
        cm?.clearPrimaryClip()
        assertFalse(device.hasObject(By.textContains("812934")))
        enableLock()
        device.pressHome()
        device.wait(Until.gone(By.text("1 recent code")),5000)
        context.startActivity(Intent(context,MainActivity::class.java).addFlags(Intent.FLAG_ACTIVITY_NEW_TASK))
        show(By.text("Unlock"))
        assertFalse(device.hasObject(By.text("1 recent code")))
    }

    @Test fun rememberOnlyOnThisPhone(){
        start()
        signIn()
        show(By.text("Lock off"))
        assertTrue(PhoneKey.remembered(context))
        assertFalse(PhoneKey.lockEnabled(context))
        show(By.descContains("Revised vendor quote")).click()
        show(By.text("SUMMARY"))
        device.pressHome()
        device.wait(Until.gone(By.text("SUMMARY")),5000)
        context.startActivity(Intent(context,MainActivity::class.java).addFlags(Intent.FLAG_ACTIVITY_NEW_TASK))
        show(By.text("SUMMARY"))
        inst.startActivitySync(Intent(context,MainActivity::class.java).addFlags(
            Intent.FLAG_ACTIVITY_NEW_TASK or Intent.FLAG_ACTIVITY_CLEAR_TASK))
        show(By.descContains("Revised vendor quote"))
        show(By.text("Lock off")).click()
        assertFalse(device.hasObject(By.text("Lock now")))
        show(By.text("Sign out")).click()
        show(By.text("Unlock"))
        assertFalse(PhoneKey.remembered(context))
        start()
    }

    // Run only on a dedicated test emulator with a synthetic enrolled finger.
    // Supply -e biometric true and simulate a touch at each positive prompt.
    @Test fun enrolledDeviceSignature(){
        org.junit.Assume.assumeTrue(InstrumentationRegistry.getArguments().getString("biometric")=="true")
        assertTrue(PhoneKey.canScan(context))
        start()
        signIn()
        enableLock()
        assertTrue(PhoneKey.remembered(context))
        device.pressHome()
        device.wait(Until.gone(By.text("Lock on")),5000)
        context.startActivity(Intent(context,MainActivity::class.java).addFlags(Intent.FLAG_ACTIVITY_NEW_TASK))
        show(By.text("Cancel")).click()
        show(By.text("Unlock"))
        assertFalse(device.hasObject(By.descContains("Revised vendor quote")))
        show(By.text("Use fingerprint or face")).click()
        assertTrue(device.wait(Until.hasObject(By.descContains("Revised vendor quote")),45000))
        show(By.text("Lock on")).click()
        show(By.text("Lock on exit")).click()
        assertTrue(device.wait(Until.hasObject(By.text("Done").enabled(true)),45000))
        show(By.text("Done")).click()
        show(By.text("Lock off"))
        assertFalse(PhoneKey.lockEnabled(context))
        inst.startActivitySync(Intent(context,MainActivity::class.java).addFlags(
            Intent.FLAG_ACTIVITY_NEW_TASK or Intent.FLAG_ACTIVITY_CLEAR_TASK))
        show(By.descContains("Revised vendor quote"))
        show(By.text("Lock off")).click()
        show(By.text("Sign out")).click()
        show(By.text("Unlock"))
    }

    @Test fun privateBackgroundAlerts(){
        inst.uiAutomation.grantRuntimePermission(context.packageName,android.Manifest.permission.POST_NOTIFICATIONS)
        val jobs=context.getSystemService(android.app.job.JobScheduler::class.java)!!
        val notifications=context.getSystemService(android.app.NotificationManager::class.java)!!
        fun active()=notifications.activeNotifications.filter { it.id==MailAlerts.JOB }
        MailAlerts.disable(context)
        try {
            start()
            signIn()
            show(By.desc("Mail alerts off")).click()
            show(By.text("Enable alerts")).click()
            show(By.desc("Mail alerts on"))
            device.pressHome()
            val job=jobs.getPendingJob(MailAlerts.JOB)!!
            assertTrue(job.isPersisted && job.isPeriodic && job.isRequireBatteryNotLow)
            assertTrue(job.requiredNetwork!=null && job.intervalMillis>=900000L)
            var current=""
            kotlinx.coroutines.runBlocking {
                MailAlerts.checkMail(context){grant->
                    val denied=runCatching{Relay.page(grant,"inbox")}.exceptionOrNull()
                    assertTrue(denied is RelayError && denied.status==403)
                    current=Relay.arrival(grant)
                    current
                }
                assertTrue(active().isEmpty())
                val changed=current.take(32)+"a".repeat(32)
                MailAlerts.checkMail(context){changed}
                kotlinx.coroutines.delay(700)
                val posted=active().single()
                assertEquals("New mail",posted.notification.extras.getString(android.app.Notification.EXTRA_TITLE))
                assertEquals(android.app.Notification.VISIBILITY_PRIVATE,posted.notification.visibility)
                MailAlerts.checkMail(context){changed}
                kotlinx.coroutines.delay(400)
                assertEquals(posted.postTime,active().single().postTime)
            }
            context.startActivity(Intent(context,MainActivity::class.java).addFlags(Intent.FLAG_ACTIVITY_NEW_TASK))
            show(By.descContains("Revised vendor quote"))
            show(By.desc("Mail alerts on")).click()
            show(By.text("Turn off")).click()
            show(By.desc("Mail alerts off"))
            assertNull(jobs.getPendingJob(MailAlerts.JOB))
            assertFalse(MailAlerts.enabled(context))
        } finally {MailAlerts.disable(context)}
    }

    @Test fun liveReaderContract(){
        assertEquals("https://localhost:18443",BuildConfig.ORIGIN)
        assertFalse(NetworkSecurityPolicy.getInstance().isCleartextTrafficPermitted("localhost"))
        assertFalse(NetworkSecurityPolicy.getInstance().isCleartextTrafficPermitted("example.org"))
        assertEquals(0, context.applicationInfo.flags and android.content.pm.ApplicationInfo.FLAG_ALLOW_BACKUP)
        val denied=runCatching { Relay.login("synthetic-invalid","") }.exceptionOrNull()
        assertTrue("Invalid login must be rejected",denied is RelayError && denied.status==401)
        val token=Relay.login(fixture,"")
        try {
            val first=Relay.page(token,"inbox")
            assertEquals(30,first.rows.size)
            assertEquals(30,first.next)
            assertTrue(first.rows.first().important && first.rows.first().due.isNotEmpty())
            val exempt=first.rows.first{it.subject=="Private appointment"}
            assertTrue(exempt.excluded && exempt.summary.isEmpty() && exempt.code.isEmpty())
            val next=Relay.page(token,"inbox",snapshot=first.snapshot,offset=first.next)
            assertEquals(12,next.rows.size)
            assertFalse(next.rows.any{row->first.rows.any{it.id==row.id}})
            val stale=runCatching{Relay.page(token,"inbox",snapshot="a".repeat(64),offset=first.next)}.exceptionOrNull()
            assertTrue(stale is RelayError && stale.status==409)
            assertEquals(3,Relay.page(token,"unread").rows.size)
            assertEquals(1,Relay.page(token,"important").rows.size)
            assertEquals(1,Relay.page(token,"folder",folder="Travel").rows.size)
            assertTrue(Relay.page(token,"search",query="Removed from Gmail").rows.isEmpty())
            val code=Relay.page(token,"codes").rows.single{it.code.isNotEmpty()}
            assertTrue(code.code=="003971")
            assertTrue(Relay.page(token,"detail",id=code.id,snapshot=first.snapshot).rows.single().body.contains("003 971"))
        } finally {Relay.logout(token)}
        val locked=runCatching{Relay.status(token)}.exceptionOrNull()
        assertTrue(locked is RelayError && locked.status==401)
    }
}
