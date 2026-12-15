// SPDX-FileCopyrightText: MailCraft contributors
// SPDX-License-Identifier: MIT OR Apache-2.0
package work.mailcraft.personal

import android.content.Intent
import android.graphics.Bitmap
import android.graphics.Canvas
import android.view.WindowManager
import androidx.activity.compose.setContent
import androidx.test.ext.junit.runners.AndroidJUnit4
import androidx.test.platform.app.InstrumentationRegistry
import androidx.test.uiautomator.UiDevice
import java.time.LocalDate
import java.io.File
import org.junit.Test
import org.junit.runner.RunWith

// Only render invented design fixtures. No network, login or window capture.
@RunWith(AndroidJUnit4::class)
class GalleryTest {
    @Test fun sampleLayouts() {
        val inst=InstrumentationRegistry.getInstrumentation()
        val ctx=inst.targetContext
        val activity=inst.startActivitySync(Intent(ctx,MainActivity::class.java).addFlags(Intent.FLAG_ACTIVITY_NEW_TASK or Intent.FLAG_ACTIVITY_CLEAR_TASK)) as MainActivity
        val device=UiDevice.getInstance(inst)
        val now=System.currentTimeMillis()/1000
        fun mail(n:Int,name:String,sub:String,preview:String,category:String,code:String="",days:Long?=null,priority:Boolean=false):MailRow =
            MailRow(n.toString(),name,name.substringBefore(' ').lowercase()+"@example.org",sub,preview,preview,"","Inbox",now-n*60,priority,n>15,days?.let{LocalDate.now().plusDays(it).toString()}.orEmpty(),code,false,listOf(category))
        val budget=mail(12,"Elena Park","Revised vendor quote","Can you confirm the new total before the next order closes?","Projects",days=1,priority=true)
        val rows=listOf(
            mail(2,"Kestrel Cloud","Your sign-in code","Use this code within ten minutes.","Security","003971"),
            mail(5,"Northline Air","Your flight to Seattle has changed","Flight now leaves at 7:10 AM. Check in at Terminal 2 by 6:25 AM.","Travel",days=0,priority=true),
            budget,
            mail(16,"Harbor Bank","Confirm your new device","Your confirmation code is valid for five minutes.","Finance","482916"),
            mail(26,"Mira Chen","Friday planning session","Please share the updated slides and two budget options by Thursday.","Meetings",priority=true),
            mail(48,"Oak & Pine","Your order is on the way","Your desk lamp is arriving on Thursday.","Orders"),
            mail(84,"Sam Rivera","Workshop photographs","Help me choose the cover photo for our recap.","Projects"),
            mail(127,"Harbor Books","Receipt for your purchase","Paid $28 for The Design of Everyday Things.","Receipts")
        )
        val detail=MailRow(budget.id,budget.sender,"elena.park@example.org",budget.subject,budget.preview,
            "Hi Jordan,\n\nThe supplier just sent the updated quote for the lab. The new total is $4,280, down $340 from the previous version. It includes the power supply and the mounting rails.\n\nProcurement closes the next batch tomorrow at 9 AM. Can you confirm the new total before then? I can place the order as soon as I hear from you.\n\nThanks,\nElena",
            "Confirm the revised $4,280 equipment quote before Wednesday at 9 AM. The new quote saves $340.","Projects",budget.date,true,false,budget.due,"",false,listOf("Projects","Finance"))
        fun render(tag:String,model:ReaderState,mode:Appearance=Appearance.Light) {
            inst.runOnMainSync {
                check(activity.window.attributes.flags and WindowManager.LayoutParams.FLAG_SECURE != 0)
                activity.setContent { ReaderTheme(mode){ ReaderViews(model){_,_->} } }
            }
            val ready = when(tag){
                "detail" -> androidx.test.uiautomator.By.text("SUMMARY")
                "codes" -> androidx.test.uiautomator.By.text("Verification Codes")
                "search" -> androidx.test.uiautomator.By.text("Harbor")
                else -> androidx.test.uiautomator.By.text("RECENT CODES")
            }
            check(device.wait(androidx.test.uiautomator.Until.hasObject(ready),5000))
            inst.waitForIdleSync()
            device.waitForIdle(1500L)
            inst.runOnMainSync {
                val view=activity.findViewById<android.view.View>(android.R.id.content)
                val bitmap=Bitmap.createBitmap(view.width,view.height,Bitmap.Config.ARGB_8888)
                view.draw(Canvas(bitmap))
                File(ctx.cacheDir,"sample-$tag.png").outputStream().use {bitmap.compress(Bitmap.CompressFormat.PNG,100,it)}
                bitmap.recycle()
            }
        }
        try {
            render("inbox",ReaderState(rows=rows))
            render("detail",ReaderState(screen="detail",detail=detail),Appearance.Dark)
            render("codes",ReaderState(screen="codes",rows=rows.filter{it.code.isNotBlank()}),Appearance.Dark)
            render("search",ReaderState(screen="search",query="Harbor",rows=rows.filter{it.sender.startsWith("Harbor")}))
        } finally { inst.runOnMainSync{ activity.finish() } }
    }
}
