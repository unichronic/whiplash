package app.wpass

import android.app.Notification
import android.app.Service
import android.app.job.JobInfo
import android.app.job.JobParameters
import android.app.job.JobScheduler
import android.app.job.JobService
import android.content.BroadcastReceiver
import android.content.ComponentName
import android.content.Context
import android.content.Intent
import android.content.IntentFilter
import android.content.pm.ServiceInfo
import android.os.BatteryManager
import android.os.Build
import android.os.Handler
import mobile.Mobile

/** Runs when the phone is charging and online, and hands over to DockService. */
class DockJob : JobService() {
    override fun onStartJob(params: JobParameters): Boolean {
        Core.init(this)
        runCatching { startForegroundService(Intent(this, DockService::class.java)) }
        return false // nothing left running inside the job
    }

    override fun onStopJob(params: JobParameters) = false

    companion object {
        /** Periodic (every 15 min at most), only while charging + online. Idempotent. */
        fun schedule(ctx: Context) {
            val js = ctx.getSystemService(JobScheduler::class.java)
            if (js.getPendingJob(1) != null) return
            js.schedule(
                JobInfo.Builder(1, ComponentName(ctx, DockJob::class.java))
                    .setRequiresCharging(true)
                    .setRequiredNetworkType(JobInfo.NETWORK_TYPE_ANY)
                    .setPeriodic(15 * 60 * 1000L)
                    .setPersisted(true)
                    .build()
            )
        }
    }
}

/** Holds the "power" reason while charging: WhatsApp stays connected, the brief runs on charger power. */
class DockService : Service() {
    private val unplugged = object : BroadcastReceiver() {
        override fun onReceive(c: Context, i: Intent) = stopSelf()
    }

    override fun onBind(intent: Intent?) = null

    override fun onCreate() {
        super.onCreate()
        Core.init(this)
        val n = Notification.Builder(this, Core.CH_DOCK)
            .setSmallIcon(R.drawable.ic_launcher_fg)
            .setContentTitle("Syncing while charging")
            .build()
        if (Build.VERSION.SDK_INT >= 34) {
            startForeground(1, n, ServiceInfo.FOREGROUND_SERVICE_TYPE_SPECIAL_USE)
        } else {
            startForeground(1, n)
        }
        registerReceiver(unplugged, IntentFilter(Intent.ACTION_POWER_DISCONNECTED))
        if (!charging()) { // the job may fire just as the cable comes out
            stopSelf()
            return
        }
        Mobile.setReason("power", true)
    }

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int) = START_NOT_STICKY

    override fun onDestroy() {
        runCatching { unregisterReceiver(unplugged) }
        Mobile.setReason("power", false)
        super.onDestroy()
    }

    private fun charging(): Boolean =
        getSystemService(BatteryManager::class.java).isCharging
}

/**
 * Keeps Whiplash running while you switch to WhatsApp to type the linking code:
 * Android freezes background apps within seconds, which drops the pairing
 * connection. Stops when linked or after 3 minutes.
 */
class LinkService : Service() {
    override fun onBind(intent: Intent?) = null

    override fun onCreate() {
        super.onCreate()
        val n = Notification.Builder(this, Core.CH_DOCK)
            .setSmallIcon(R.drawable.ic_launcher_fg)
            .setContentTitle("Linking to WhatsApp…")
            .build()
        if (Build.VERSION.SDK_INT >= 34) {
            startForeground(2, n, ServiceInfo.FOREGROUND_SERVICE_TYPE_SPECIAL_USE)
        } else {
            startForeground(2, n)
        }
        Handler(mainLooper).postDelayed({ stopSelf() }, 3 * 60_000L)
    }

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int) = START_NOT_STICKY
}
