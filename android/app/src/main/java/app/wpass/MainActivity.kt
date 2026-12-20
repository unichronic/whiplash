package app.wpass

import android.Manifest
import android.app.Activity
import android.content.ClipData
import android.content.ClipboardManager
import android.content.Intent
import android.net.Uri
import android.os.Build
import android.os.Bundle
import android.os.PowerManager
import android.provider.Settings
import android.text.InputType
import android.text.TextUtils
import android.view.Gravity
import android.view.View
import android.view.ViewGroup
import android.view.WindowInsets
import android.view.inputmethod.EditorInfo
import android.widget.BaseAdapter
import android.widget.EditText
import android.widget.FrameLayout
import android.widget.HorizontalScrollView
import android.widget.LinearLayout
import android.widget.ListView
import android.widget.ScrollView
import android.widget.TextView
import android.widget.Toast
import mobile.Mobile
import org.json.JSONArray
import org.json.JSONObject

/** Framework views only (no AndroidX, no WebView). Screens: Chats, Chat, Briefs, Settings, Debug, Link. */
@Suppress("DEPRECATION") // framework APIs kept for API 26 support; no AndroidX shims
class MainActivity : Activity() {
    private val p get() = Ui.p
    private fun dp(v: Int) = Ui.dp(v)

    private lateinit var topSlot: LinearLayout       // top bar slot
    private lateinit var body: FrameLayout       // screen slot
    private lateinit var nav: LinearLayout       // bottom navigation
    private var tab = "chats"
    private var back: (() -> Unit)? = null       // set while a sub-screen is open

    private val MATCH = ViewGroup.LayoutParams.MATCH_PARENT
    private val WRAP = ViewGroup.LayoutParams.WRAP_CONTENT

    override fun onCreate(state: Bundle?) {
        super.onCreate(state)
        Ui.init(this)
        Core.init(this)
        DockJob.schedule(this)
        if (Build.VERSION.SDK_INT >= 33) requestPermissions(arrayOf(Manifest.permission.POST_NOTIFICATIONS), 1)

        window.statusBarColor = p.bar
        window.navigationBarColor = p.bg
        if (!p.dark) window.decorView.systemUiVisibility =
            View.SYSTEM_UI_FLAG_LIGHT_STATUS_BAR or View.SYSTEM_UI_FLAG_LIGHT_NAVIGATION_BAR

        topSlot = LinearLayout(this).apply { orientation = LinearLayout.VERTICAL }
        body = FrameLayout(this)
        nav = LinearLayout(this).apply { gravity = Gravity.CENTER; setBackgroundColor(p.bg) }
        val root = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            setBackgroundColor(p.bar)
            addView(topSlot, LinearLayout.LayoutParams(MATCH, WRAP))
            addView(body, LinearLayout.LayoutParams(MATCH, 0, 1f))
            addView(divider())
            addView(nav, LinearLayout.LayoutParams(MATCH, dp(64)))
            // Android 15 draws edge to edge: pad for system bars and the keyboard.
            setOnApplyWindowInsetsListener { v, ins ->
                if (Build.VERSION.SDK_INT >= 30) {
                    val b = ins.getInsets(WindowInsets.Type.systemBars() or WindowInsets.Type.ime())
                    v.setPadding(b.left, b.top, b.right, b.bottom)
                } else {
                    v.setPadding(ins.systemWindowInsetLeft, ins.systemWindowInsetTop, ins.systemWindowInsetRight, ins.systemWindowInsetBottom)
                }
                ins
            }
        }
        setContentView(root)

        Core.onPaired = {
            stopService(Intent(this, LinkService::class.java))
            toast("Linked. Fetching recent messages…"); showTab("chats")
        }
        tab = intent.getStringExtra("tab") ?: "chats"
        if (paired()) showTab(tab) else showLink()
    }

    override fun onStart() { super.onStart(); Mobile.setReason("ui", true) }
    override fun onStop() { Mobile.setReason("ui", false); super.onStop() }

    override fun onNewIntent(intent: Intent) {
        super.onNewIntent(intent)
        intent.getStringExtra("tab")?.let { showTab(it) }
    }

    @Deprecated("Activity back handling; no AndroidX dispatcher")
    override fun onBackPressed() {
        val b = back
        if (b != null) b() else super.onBackPressed()
    }

    private fun paired() = JSONObject(Mobile.status()).optBoolean("paired")

    // ---------------------------------------------------------------- frame

    private fun topBar(title: String, titleColor: Int = p.title, right: View? = null, left: View? = null) {
        topSlot.removeAllViews()
        val row = LinearLayout(this).apply {
            gravity = Gravity.CENTER_VERTICAL
            setPadding(dp(16), 0, dp(8), 0)
            setBackgroundColor(p.bar)
        }
        left?.let { row.addView(it) }
        row.addView(Ui.text(this, title, 24f, titleColor).apply {
            typeface = Ui.heavy
            maxLines = 1; ellipsize = TextUtils.TruncateAt.END
        }, LinearLayout.LayoutParams(0, WRAP, 1f))
        right?.let { row.addView(it) }
        topSlot.addView(row, LinearLayout.LayoutParams(MATCH, dp(60)))
    }

    private fun setNav(visible: Boolean) {
        nav.visibility = if (visible) View.VISIBLE else View.GONE
        nav.removeAllViews()
        if (!visible) return
        for ((id, label) in listOf("chats" to "Chats", "briefs" to "Briefs", "settings" to "Settings")) {
            val on = id == tab
            nav.addView(Ui.text(this, label, 14f, if (on) p.onAccent else p.sub, bold = true).apply {
                gravity = Gravity.CENTER
                setPadding(dp(20), dp(8), dp(20) + if (on) Ui.shadowPad() else 0, dp(8) + if (on) Ui.shadowPad() else 0)
                if (on) background = Ui.brutal(p.accent, 10)
                setOnClickListener { showTab(id) }
            }, LinearLayout.LayoutParams(0, WRAP, 1f).apply { setMargins(dp(12), 0, dp(12), 0) })
        }
    }

    private fun showTab(id: String) {
        tab = id
        back = null
        when (id) {
            "briefs" -> showBriefs()
            "settings" -> showSettings()
            else -> showChats()
        }
        setNav(true)
    }

    private fun divider() = View(this).apply {
        setBackgroundColor(p.divider)
        layoutParams = LinearLayout.LayoutParams(MATCH, maxOf(1, dp(1) / 2))
    }

    private fun chip(label: String, on: Boolean, filled: Boolean = false, click: () -> Unit) =
        Ui.text(this, label, 14f, when {
            filled -> p.onAccent; on -> p.chipOnText; else -> p.text
        }, bold = true).apply {
            setPadding(dp(14), dp(6), dp(14), dp(6))
            background = Ui.round(if (filled || on) p.accent else p.chip, 10)
            setOnClickListener { click() }
        }

    private fun chipRow(vararg chips: View) = HorizontalScrollView(this).apply {
        isHorizontalScrollBarEnabled = false
        addView(LinearLayout(this@MainActivity).apply {
            setPadding(dp(12), dp(8), dp(12), dp(8))
            chips.forEach { addView(it, LinearLayout.LayoutParams(WRAP, WRAP).apply { marginEnd = dp(8) }) }
        })
    }

    private fun toast(s: String) = Toast.makeText(this, s, Toast.LENGTH_SHORT).show()

    private fun err(e: Throwable) = toast(e.message ?: "Something went wrong")

    // ---------------------------------------------------------------- chats

    private var unreadOnly = false

    private fun showChats() {
        topBar("Whiplash")
        val search = EditText(this).apply {
            hint = "Search"
            setHintTextColor(p.sub); setTextColor(p.text); textSize = 16f
            isSingleLine = true
            background = Ui.round(p.field, 24)
            setPadding(dp(16), dp(10), dp(16), dp(10))
        }
        val list = ListView(this).apply { divider = null; setBackgroundColor(p.bg) }
        var all = listOf<JSONObject>()
        val adapter = ChatAdapter()
        list.adapter = adapter

        fun refresh() {
            val q = search.text.toString().trim().lowercase()
            val rows = all.filter { (!unreadOnly || it.optInt("unread") > 0) && (q.isEmpty() || it.optString("name").lowercase().contains(q)) }
            val totalUnread = all.sumOf { it.optInt("unread") }
            val everything = JSONObject().put("id", "").put("name", "All chats").put("unread", totalUnread)
            adapter.rows = if (q.isEmpty()) listOf(everything) + rows else rows
            adapter.notifyDataSetChanged()
        }
        fun load() = Core.run({ Mobile.chats() }) { r ->
            r.onSuccess { s -> all = JSONArray(s).let { a -> (0 until a.length()).map { a.getJSONObject(it) } }; refresh() }
        }
        search.addTextChangedListener(SimpleWatcher { refresh() })

        lateinit var chips: HorizontalScrollView
        fun drawChips() {
            val fresh = chipRow(
                chip("All", !unreadOnly) { unreadOnly = false; drawChips(); refresh() },
                chip("Unread", unreadOnly) { unreadOnly = true; drawChips(); refresh() },
            )
            val parent = chips.parent as LinearLayout
            val i = parent.indexOfChild(chips)
            parent.removeViewAt(i); parent.addView(fresh, i); chips = fresh
        }
        chips = chipRow()
        val col = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            setBackgroundColor(p.bg)
            addView(search, LinearLayout.LayoutParams(MATCH, WRAP).apply { setMargins(dp(16), dp(4), dp(16), dp(4)) })
            addView(chips)
            addView(list, LinearLayout.LayoutParams(MATCH, 0, 1f))
        }
        drawChips()
        list.setOnItemClickListener { _, _, pos, _ ->
            val c = adapter.rows[pos]
            showChat(c.optString("id"), c.optString("name"), c.optInt("unread"))
        }
        body.removeAllViews(); body.addView(col)
        Core.onChats = { load() }
        load()
        Core.run({ Mobile.sync() }) { r -> r.onFailure { /* offline: stored chats still show */ }; load() }
    }

    private inner class ChatAdapter : BaseAdapter() {
        var rows = listOf<JSONObject>()
        override fun getCount() = rows.size
        override fun getItem(i: Int) = rows[i]
        override fun getItemId(i: Int) = i.toLong()
        override fun getView(i: Int, convert: View?, parent: ViewGroup?): View {
            val c = rows[i]
            val name = c.optString("name")
            val unread = c.optInt("unread")
            val all = c.optString("id").isEmpty()
            val row = LinearLayout(this@MainActivity).apply {
                gravity = Gravity.CENTER_VERTICAL
                setPadding(dp(12), dp(10), dp(12) + Ui.shadowPad(), dp(10) + Ui.shadowPad())
                background = Ui.brutal(if (all) p.accent else p.bubbleIn, 12)
            }
            row.addView(Ui.avatar(this@MainActivity, if (all) "∑" else name, 46), LinearLayout.LayoutParams(dp(46), dp(46)))
            val mid = LinearLayout(this@MainActivity).apply { orientation = LinearLayout.VERTICAL; setPadding(dp(12), 0, dp(8), 0) }
            val ink = if (all) p.onAccent else p.text
            mid.addView(Ui.text(this@MainActivity, name, 16.5f, ink, bold = true).apply { maxLines = 1; ellipsize = TextUtils.TruncateAt.END })
            val preview = when {
                all -> if (unread == 0) "You're all caught up" else "Catch up on $unread unread across every chat"
                c.optString("last").isNotEmpty() -> c.optString("last")
                else -> ""
            }
            mid.addView(Ui.text(this@MainActivity, preview, 14f, if (all) p.onAccent else p.sub).apply { maxLines = 1; ellipsize = TextUtils.TruncateAt.END })
            row.addView(mid, LinearLayout.LayoutParams(0, WRAP, 1f))
            val right = LinearLayout(this@MainActivity).apply { orientation = LinearLayout.VERTICAL; gravity = Gravity.END }
            if (!all) right.addView(Ui.text(this@MainActivity, Ui.shortTime(c.optString("last_at")), 12f, if (unread > 0) p.green else p.sub).apply { isSingleLine = true },
                // WRAP, not the default MATCH_PARENT: a match-width child doesn't count when the column sizes itself
                LinearLayout.LayoutParams(WRAP, WRAP).apply { gravity = Gravity.END })
            if (unread > 0) right.addView(Ui.text(this@MainActivity, "$unread", 12f, p.badgeText, bold = true).apply {
                gravity = Gravity.CENTER
                minWidth = dp(24); minHeight = dp(22)
                setPadding(dp(6), 0, dp(6), 0)
                background = Ui.round(p.badge, 8)
            }, LinearLayout.LayoutParams(WRAP, WRAP).apply { topMargin = dp(4); gravity = Gravity.END })
            row.addView(right, LinearLayout.LayoutParams(WRAP, WRAP))
            return FrameLayout(this@MainActivity).apply {
                setPadding(dp(12), dp(5), dp(12), dp(5))
                addView(row)
            }
        }
    }

    // ---------------------------------------------------------------- one chat: summarize + ask

    private fun showChat(id: String, name: String, unread: Int = 0) {
        setNav(false)
        back = { showTab("chats") }
        val arrow = Ui.text(this, "←", 22f, p.text).apply {
            setPadding(0, 0, dp(12), 0)
            setOnClickListener { back?.invoke() }
        }
        topBar(name, p.text, left = LinearLayout(this).apply {
            gravity = Gravity.CENTER_VERTICAL
            addView(arrow)
            addView(Ui.avatar(this@MainActivity, if (id.isEmpty()) "∑" else name, 38), LinearLayout.LayoutParams(dp(38), dp(38)).apply { marginEnd = dp(12) })
        })

        var scope = if (unread > 0) "unread" else ""
        val history = mutableListOf<Pair<String, String>>()
        val thread = LinearLayout(this).apply { orientation = LinearLayout.VERTICAL; setPadding(dp(8), dp(8), dp(8), dp(8)) }
        val scroll = ScrollView(this).apply { setBackgroundColor(p.wallpaper); addView(thread) }

        fun scopeJson(): JSONObject {
            val o = JSONObject()
            if (id.isNotEmpty()) o.put("chats", JSONArray().put(id))
            val now = System.currentTimeMillis() / 1000
            when (scope) {
                "unread" -> o.put("unread_only", true)
                "24h" -> o.put("from", now - 86400)
                "7d" -> o.put("from", now - 7 * 86400)
            }
            return o
        }
        fun bubble(text: CharSequence, out: Boolean, meta: String? = null): TextView {
            val box = LinearLayout(this).apply { orientation = LinearLayout.VERTICAL; gravity = if (out) Gravity.END else Gravity.START }
            meta?.let { box.addView(Ui.text(this, it, 12f, p.green, bold = true).apply { setPadding(dp(4), 0, 0, dp(2)) }) }
            val t = Ui.text(this, text, 15.5f, p.text).apply {
                setTextIsSelectable(true)
                setLineSpacing(0f, 1.12f)
                setPadding(dp(12), dp(8), dp(12) + Ui.shadowPad(), dp(8) + Ui.shadowPad())
                background = Ui.bubble(if (out) p.bubbleOut else p.bubbleIn, out)
                maxWidth = (resources.displayMetrics.widthPixels * 0.85).toInt()
            }
            box.addView(t, LinearLayout.LayoutParams(WRAP, WRAP))
            thread.addView(box, LinearLayout.LayoutParams(MATCH, WRAP).apply { topMargin = dp(6) })
            scroll.post { scroll.fullScroll(View.FOCUS_DOWN) }
            return t
        }
        fun ask(label: String, call: () -> String, q: String?) {
            bubble(label, out = true)
            val pending = bubble("…", out = false)
            Core.run(call) { r ->
                r.onSuccess { s ->
                    val o = JSONObject(s)
                    val text = o.optString("text")
                    pending.text = Ui.md(text)
                    if (q != null) history += q to text else history += "Summarize these messages." to text
                }.onFailure { e -> pending.text = "⚠️ " + (e.message ?: "failed") }
                scroll.post { scroll.fullScroll(View.FOCUS_DOWN) }
            }
        }

        fun summarize(label: String) {
            val sc = scopeJson().toString()
            val card = SummaryCard(this, label) { v -> scrollToView(scroll, v) }
            thread.addView(card, LinearLayout.LayoutParams(MATCH, WRAP).apply { topMargin = dp(6) })
            scroll.post { scrollToView(scroll, card) }
            Core.onProgress = { j ->
                val o = JSONObject(j)
                card.progress(o.optInt("done"), o.optInt("total"), o.optJSONObject("summary") ?: JSONObject())
            }
            Core.run({ Mobile.digest(sc) }) { r ->
                Core.onProgress = null
                r.onSuccess { s ->
                    val o = JSONObject(s)
                    card.finish(o.optJSONObject("summary"), o.optInt("count"), o.optString("text"))
                    history += "Summarize these messages." to card.asText()
                    val left = JSONObject(Mobile.status()).optInt("ai_requests_left", -1)
                    if (left in 0..20) toast("$left AI requests left today")
                }.onFailure { e -> card.fail(e.message ?: "failed") }
            }
        }

        lateinit var chips: HorizontalScrollView
        fun drawChips() {
            val labels = listOf("unread" to "Unread", "24h" to "24 hours", "7d" to "7 days", "all" to "All time")
            // Tapping a range summarizes it straight away (cached, so re-taps are free).
            val views = labels.map { (k, l) -> chip(l, scope == k) { scope = k; history.clear(); thread.removeAllViews(); drawChips(); summarize(l) } }
            val fresh = chipRow(*views.toTypedArray()).apply { setBackgroundColor(p.bg) }
            val parent = chips.parent as LinearLayout
            val i = parent.indexOfChild(chips)
            parent.removeViewAt(i); parent.addView(fresh, i); chips = fresh
        }

        val input = EditText(this).apply {
            hint = "Ask about these messages"
            setHintTextColor(p.sub); setTextColor(p.text); textSize = 16f
            maxLines = 4
            inputType = InputType.TYPE_CLASS_TEXT or InputType.TYPE_TEXT_FLAG_CAP_SENTENCES or InputType.TYPE_TEXT_FLAG_MULTI_LINE
            imeOptions = EditorInfo.IME_ACTION_SEND
            background = Ui.round(p.bubbleIn, 12)
            setPadding(dp(16), dp(10), dp(16), dp(10))
        }
        fun send() {
            val q = input.text.toString().trim()
            if (q.isEmpty()) return
            input.setText("")
            val req = scopeJson().put("question", q).put("history",
                JSONArray(history.map { JSONObject().put("q", it.first).put("a", it.second) })).toString()
            ask(q, { Mobile.ask(req) }, q)
        }
        val sendBtn = Ui.text(this, "➤", 18f, p.onAccent).apply {
            gravity = Gravity.CENTER
            setPadding(0, 0, Ui.shadowPad(), Ui.shadowPad())
            background = Ui.brutal(p.accent, 12)
            setOnClickListener { send() }
        }
        input.setOnEditorActionListener { _, a, _ -> if (a == EditorInfo.IME_ACTION_SEND) { send(); true } else false }
        val bar = LinearLayout(this).apply {
            gravity = Gravity.CENTER_VERTICAL
            setPadding(dp(6), dp(6), dp(6), dp(6))
            setBackgroundColor(p.wallpaper)
            addView(input, LinearLayout.LayoutParams(0, WRAP, 1f).apply { marginEnd = dp(6) })
            addView(sendBtn, LinearLayout.LayoutParams(dp(48), dp(48)))
        }

        chips = chipRow()
        val col = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            addView(chips)
            addView(scroll, LinearLayout.LayoutParams(MATCH, 0, 1f))
            addView(bar)
        }
        drawChips()
        body.removeAllViews(); body.addView(col)
        // Opening a chat with unread messages shows their summary right away.
        if (unread > 0) summarize("Unread")
        else bubble("No unread messages. Tap a range to summarize it, or ask anything about this chat.", out = false)
    }

    // ---------------------------------------------------------------- briefs

    private fun showBriefs() {
        val list = LinearLayout(this).apply { orientation = LinearLayout.VERTICAL; setPadding(dp(8), dp(8), dp(8), dp(16)) }
        val scroll = ScrollView(this).apply { setBackgroundColor(p.wallpaper); addView(list) }
        var writeNow: () -> Unit = {}
        fun render(s: String) {
            list.removeAllViews()
            val a = JSONArray(s)
            if (a.length() == 0) {
                list.addView(Ui.text(this, "No briefs yet", 20f, p.text).apply { typeface = Ui.heavy; gravity = Gravity.CENTER; setPadding(dp(24), dp(48), dp(24), dp(6)) },
                    LinearLayout.LayoutParams(MATCH, WRAP))
                list.addView(Ui.text(this, "Each morning while the phone charges, Whiplash writes one page on what needs you, what changed and what's coming up.", 15f, p.sub).apply {
                    gravity = Gravity.CENTER; setPadding(dp(24), 0, dp(24), dp(20))
                }, LinearLayout.LayoutParams(MATCH, WRAP))
                list.addView(Ui.text(this, "Write today's brief", 15f, p.onAccent, bold = true).apply {
                    gravity = Gravity.CENTER
                    setPadding(dp(20), dp(12), dp(20) + Ui.shadowPad(), dp(12) + Ui.shadowPad())
                    background = Ui.brutal(p.accent, 12)
                    setOnClickListener { writeNow() }
                }, LinearLayout.LayoutParams(WRAP, WRAP).apply { gravity = Gravity.CENTER_HORIZONTAL })
            }
            for (i in 0 until a.length()) {
                val b = a.getJSONObject(i)
                list.addView(Ui.text(this, Ui.dayLabel(b.optString("day")), 12.5f, p.sub).apply {
                    setPadding(dp(10), dp(4), dp(10), dp(4))
                    background = Ui.round(p.dateChip, 8)
                }, LinearLayout.LayoutParams(WRAP, WRAP).apply { gravity = Gravity.CENTER_HORIZONTAL; topMargin = dp(12); bottomMargin = dp(6) })
                list.addView(Ui.text(this, Ui.md(b.optString("text")), 15.5f, p.text).apply {
                    setTextIsSelectable(true)
                    setLineSpacing(0f, 1.12f)
                    setPadding(dp(14), dp(10), dp(14) + Ui.shadowPad(), dp(10) + Ui.shadowPad())
                    background = Ui.brutal(p.bubbleIn, 12)
                }, LinearLayout.LayoutParams(MATCH, WRAP))
            }
        }
        fun load() = Core.run({ Mobile.briefs() }) { r -> r.onSuccess { render(it) }.onFailure { err(it) } }
        writeNow = {
            toast("Catching up and writing the brief…")
            Core.run({ Mobile.briefNow() }) { r -> r.onFailure { err(it) }; load() }
        }
        val now = chip("Write now", false, filled = true) { writeNow() }
        topBar("Briefs", right = now)
        body.removeAllViews(); body.addView(scroll)
        Core.onChats = null
        load()
    }

    // ---------------------------------------------------------------- settings

    private fun showSettings() {
        topBar("Settings")
        Core.onChats = null
        val s = JSONObject(Mobile.getSettings())
        val col = LinearLayout(this).apply { orientation = LinearLayout.VERTICAL; setPadding(0, 0, 0, dp(24)); setBackgroundColor(p.bg) }

        fun section(title: String) = col.addView(Ui.text(this, title.uppercase(), 13f, p.green, bold = true).apply { letterSpacing = 0.08f; setPadding(dp(20), dp(22), dp(20), dp(6)) })
        fun field(label: String, value: String, hint: String = "", type: Int = InputType.TYPE_CLASS_TEXT, into: LinearLayout = col): EditText {
            into.addView(Ui.text(this, label, 13f, p.sub).apply { setPadding(dp(20), dp(8), dp(20), 0) })
            val e = EditText(this).apply {
                setText(value); this.hint = hint; inputType = type; isSingleLine = true
                setTextColor(p.text); setHintTextColor(p.sub); textSize = 16f
                background = Ui.round(p.field, 10)
                setPadding(dp(14), dp(10), dp(14), dp(10))
            }
            into.addView(e, LinearLayout.LayoutParams(MATCH, WRAP).apply { setMargins(dp(20), dp(4), dp(20), 0) })
            return e
        }
        fun button(label: String, click: () -> Unit) = col.addView(Ui.text(this, label, 15f, p.onAccent, bold = true).apply {
            gravity = Gravity.CENTER
            setPadding(dp(16), dp(12), dp(16), dp(12))
            background = Ui.brutal(p.accent, 12)
            setOnClickListener { click() }
        }, LinearLayout.LayoutParams(MATCH, WRAP).apply { setMargins(dp(20), dp(16), dp(20), 0) })
        fun row(title: String, subtitle: String, warn: Boolean = false, click: () -> Unit) = col.addView(LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            setPadding(dp(16), dp(12), dp(16) + Ui.shadowPad(), dp(12) + Ui.shadowPad())
            background = Ui.brutal(if (warn) p.badge else p.bubbleIn, 12)
            addView(Ui.text(this@MainActivity, title, 16f, if (warn) p.badgeText else p.text, bold = true))
            addView(Ui.text(this@MainActivity, subtitle, 13.5f, if (warn) p.badgeText else p.sub))
            setOnClickListener { click() }
        }, LinearLayout.LayoutParams(MATCH, WRAP).apply { setMargins(dp(20), dp(4), dp(20), dp(4)) })

        // Everyday things first; the provider plumbing sits behind "Advanced".
        val st = JSONObject(Mobile.status())
        section("WhatsApp")
        row(if (st.optBoolean("paired")) "Linked" else "Not linked — tap to link",
            if (st.optBoolean("connected")) "Connected now" else "Connects only when you open the app or charge", warn = !st.optBoolean("paired")) {
            if (!st.optBoolean("paired")) showLink()
        }
        val pm = getSystemService(PowerManager::class.java)
        val exempt = pm.isIgnoringBatteryOptimizations(packageName)
        row(if (exempt) "Syncs while charging" else "Allow syncing while charging",
            if (exempt) "Stays connected only on the charger; no battery cost." else "Tap to let Android run Whiplash's charging sync.", warn = !exempt) {
            if (!exempt) startActivity(Intent(Settings.ACTION_REQUEST_IGNORE_BATTERY_OPTIMIZATIONS, Uri.parse("package:$packageName")))
        }

        section("Daily brief")
        val at = field("Time (written while the phone charges)", s.optString("brief_at", "06:00"), "HH:MM", InputType.TYPE_CLASS_DATETIME)

        section("AI")
        val aiLeft = st.optInt("ai_requests_left", -1)
        col.addView(Ui.text(this, if (aiLeft >= 0) "$aiLeft requests left today on ${s.optString("model")}" else s.optString("model"), 14f, p.text).apply {
            setPadding(dp(20), dp(4), dp(20), 0)
        })
        val media = s.optBoolean("media", true)
        row(if (media) "Photos, voice notes & links: on" else "Photos, voice notes & links: off",
            if (media) "Described by AI so summaries include them. Downloads use mobile data. Tap to turn off."
            else "Summaries cover text only. Tap to turn on.") {
            runCatching { Mobile.saveSettings(JSONObject().put("media", !media).toString()) }
                .onSuccess { showSettings() }.onFailure { err(it) }
        }
        val adv = LinearLayout(this).apply { orientation = LinearLayout.VERTICAL; visibility = View.GONE }
        col.addView(Ui.text(this, "Advanced: provider, model, key  ▸", 14f, p.green, bold = true).apply {
            setPadding(dp(20), dp(12), dp(20), dp(4))
            setOnClickListener {
                val open = adv.visibility != View.VISIBLE
                adv.visibility = if (open) View.VISIBLE else View.GONE
                text = "Advanced: provider, model, key  " + if (open) "▾" else "▸"
            }
        })
        col.addView(adv)
        val url = field("Base URL (any OpenAI-compatible API)", s.optString("base_url"), "https://api.openai.com/v1", InputType.TYPE_CLASS_TEXT or InputType.TYPE_TEXT_VARIATION_URI, adv)
        val model = field("Model", s.optString("model"), "e.g. gpt-4o-mini", into = adv)
        val key = field("API key", "", if (s.optBoolean("key_set")) "•••••••• saved" else "paste key",
            InputType.TYPE_CLASS_TEXT or InputType.TYPE_TEXT_VARIATION_PASSWORD, adv)
        val ctx = field("Max tokens per request (8000 on Groq free)", s.optInt("context_tokens", 8000).toString(), "", InputType.TYPE_CLASS_NUMBER, adv)
        val reasoning = field("Reasoning effort (reasoning models only)", s.optString("reasoning_effort"), "blank, low, medium or high", into = adv)
        button("Save") {
            val o = JSONObject().put("base_url", url.text.toString().trim()).put("model", model.text.toString().trim())
                .put("api_key", key.text.toString().trim()).put("brief_at", at.text.toString().trim())
                .put("reasoning_effort", reasoning.text.toString().trim().lowercase())
                .put("context_tokens", ctx.text.toString().toIntOrNull() ?: 8000)
            runCatching { Mobile.saveSettings(o.toString()) }.onSuccess { toast("Saved"); key.setText("") }.onFailure { err(it) }
        }

        section("About")
        row("Debug", "Version ${st.optString("version")} · status, runs and events") { showDebug() }

        body.removeAllViews(); body.addView(ScrollView(this).apply { addView(col) })
    }

    private fun showDebug() {
        setNav(false)
        back = { showTab("settings") }
        val d = JSONObject(Mobile.debug())
        val sb = StringBuilder()
        sb.append("STATUS\n").append(d.optJSONObject("status")?.toString(2)).append("\n\nRUNS\n")
        d.optJSONArray("runs")?.let { a -> for (i in 0 until a.length()) a.getJSONObject(i).let { sb.append("${it.optString("at")}  ${it.optString("attrs")}\n") } }
        sb.append("\nEVENTS (newest first)\n")
        d.optJSONArray("events")?.let { a -> for (i in 0 until a.length()) a.getJSONObject(i).let {
            sb.append("${it.optString("at").takeLast(14)} ${it.optString("level").padEnd(5)} ${it.optString("name")} ${it.optString("attrs")}\n")
        } }
        val report = sb.toString()
        val copy = Ui.text(this, "Copy", 15f, p.green, bold = true).apply {
            setPadding(dp(12), dp(8), dp(12), dp(8))
            setOnClickListener {
                getSystemService(ClipboardManager::class.java).setPrimaryClip(ClipData.newPlainText("Whiplash report", report))
                toast("Report copied")
            }
        }
        topBar("Debug", p.text, right = copy, left = Ui.text(this, "←", 22f, p.text).apply {
            setPadding(0, 0, dp(12), 0); setOnClickListener { back?.invoke() }
        })
        body.removeAllViews()
        body.addView(ScrollView(this).apply {
            setBackgroundColor(p.bg)
            addView(Ui.text(this@MainActivity, report, 11f, p.text).apply {
                typeface = android.graphics.Typeface.MONOSPACE
                setTextIsSelectable(true)
                setPadding(dp(12), dp(12), dp(12), dp(12))
            })
        })
    }

    // ---------------------------------------------------------------- link (pairing)

    private fun showLink() {
        setNav(false)
        back = if (paired()) ({ showTab("settings") }) else null
        topBar("Link Whiplash")
        val col = LinearLayout(this).apply { orientation = LinearLayout.VERTICAL; setPadding(dp(24), dp(16), dp(24), dp(24)); setBackgroundColor(p.bg) }
        col.addView(Ui.text(this, "Whiplash reads your messages as a linked device, like WhatsApp Web, and keeps them only on this phone.", 15f, p.sub))
        val phone = EditText(this).apply {
            hint = "Your number with country code, e.g. 91 98765 43210"
            inputType = InputType.TYPE_CLASS_PHONE
            setTextColor(p.text); setHintTextColor(p.sub); textSize = 17f
            background = Ui.round(p.field, 10)
            setPadding(dp(14), dp(12), dp(14), dp(12))
        }
        col.addView(phone, LinearLayout.LayoutParams(MATCH, WRAP).apply { topMargin = dp(20) })
        val code = Ui.text(this, "", 34f, p.text, bold = true).apply { gravity = Gravity.CENTER; letterSpacing = 0.15f }
        val steps = Ui.text(this, "", 15f, p.sub)
        val go = Ui.text(this, "Get linking code", 15f, p.onAccent, bold = true).apply {
            gravity = Gravity.CENTER
            setPadding(dp(16), dp(12), dp(16), dp(12))
            background = Ui.brutal(p.accent, 12)
        }
        go.setOnClickListener {
            val n = phone.text.toString().filter { it.isDigit() }
            if (n.length < 8) { toast("Enter your full number with country code"); return@setOnClickListener }
            go.isEnabled = false
            startForegroundService(Intent(this, LinkService::class.java))
            Core.run({ Mobile.pair(n) }) { r ->
                go.isEnabled = true
                r.onSuccess {
                    code.text = it
                    steps.text = "On this phone, open WhatsApp → Settings → Linked devices → Link a device → " +
                        "Link with phone number instead, then enter the code above. Keep Whiplash open until it says Linked."
                }.onFailure { err(it) }
            }
        }
        col.addView(go, LinearLayout.LayoutParams(MATCH, WRAP).apply { topMargin = dp(16) })
        col.addView(code, LinearLayout.LayoutParams(MATCH, WRAP).apply { topMargin = dp(28) })
        col.addView(steps, LinearLayout.LayoutParams(MATCH, WRAP).apply { topMargin = dp(12) })
        body.removeAllViews(); body.addView(ScrollView(this).apply { addView(col) })
    }
}

/** Scrolls so that v (anywhere inside scroll) sits at the top. */
fun scrollToView(scroll: ScrollView, v: View) {
    val a = IntArray(2); val b = IntArray(2)
    v.getLocationInWindow(a); scroll.getLocationInWindow(b)
    scroll.smoothScrollBy(0, a[1] - b[1] - Ui.dp(8))
}

/** TextWatcher with only the callback we use. */
class SimpleWatcher(private val f: () -> Unit) : android.text.TextWatcher {
    override fun afterTextChanged(s: android.text.Editable?) = f()
    override fun beforeTextChanged(s: CharSequence?, a: Int, b: Int, c: Int) {}
    override fun onTextChanged(s: CharSequence?, a: Int, b: Int, c: Int) {}
}
