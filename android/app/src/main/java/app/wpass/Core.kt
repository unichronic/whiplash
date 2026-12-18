package app.wpass

import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.content.Context
import android.content.Intent
import android.os.Handler
import android.os.Looper
import java.io.File
import java.util.TimeZone
import java.util.concurrent.Executors
import mobile.Listener
import mobile.Mobile

/** The one bridge to the Go core. Blocking calls run on two background threads, results come back on main. */
object Core : Listener {
    private val main = Handler(Looper.getMainLooper())
    private val bg = Executors.newFixedThreadPool(2)
    private lateinit var app: Context
    private var started = false

    var onChats: (() -> Unit)? = null
    var onPaired: (() -> Unit)? = null
    var onProgress: ((String) -> Unit)? = null

    const val CH_BRIEF = "brief"
    const val CH_DOCK = "dock"

    @Synchronized
    fun init(ctx: Context) {
        if (started) return
        app = ctx.applicationContext
        Mobile.start(File(app.filesDir, "wpass").path, TimeZone.getDefault().id, this)
        val nm = app.getSystemService(NotificationManager::class.java)
        nm.createNotificationChannel(NotificationChannel(CH_BRIEF, "Daily brief", NotificationManager.IMPORTANCE_DEFAULT))
        nm.createNotificationChannel(NotificationChannel(CH_DOCK, "Syncing while charging", NotificationManager.IMPORTANCE_MIN))
        started = true
    }

    fun <T> run(work: () -> T, done: (Result<T>) -> Unit) {
        bg.execute {
            val r = runCatching(work)
            main.post { done(r) }
        }
    }

    // ---- Listener (called from Go threads) ----

    override fun chatsChanged() { main.post { onChats?.invoke() } }

    override fun paired() { main.post { onPaired?.invoke() } }

    override fun progress(json: String) { main.post { onProgress?.invoke(json) } }

    override fun briefReady(text: String) {
        val open = PendingIntent.getActivity(app, 0,
            Intent(app, MainActivity::class.java).putExtra("tab", "briefs"), PendingIntent.FLAG_IMMUTABLE)
        val n = Notification.Builder(app, CH_BRIEF)
            .setSmallIcon(R.drawable.ic_launcher_fg)
            .setContentTitle("Your WhatsApp brief")
            .setContentText(text.lineSequence().firstOrNull { it.isNotBlank() && !it.startsWith("#") } ?: "Ready")
            .setStyle(Notification.BigTextStyle().bigText(Ui.plain(text)))
            .setContentIntent(open)
            .setAutoCancel(true)
            .build()
        app.getSystemService(NotificationManager::class.java).notify(2, n)
    }

    override fun wantStop() {
        app.stopService(Intent(app, DockService::class.java))
    }
}
