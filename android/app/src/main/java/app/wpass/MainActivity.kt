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
        row.addView(Ui.text(this, title, 22f, titleColor, bold = true).apply {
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
            nav.addView(Ui.text(this, label, 13f, if (on) p.text else p.sub, bold = on).apply {
                gravity = Gravity.CENTER
                setPadding(dp(20), dp(6), dp(20), dp(6))
                if (on) background = Ui.round(p.chipOn, 16)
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
            filled -> 0xFFFFFFFF.toInt(); on -> p.chipOnText; else -> p.sub
        }, bold = on || filled).apply {
            setPadding(dp(14), dp(6), dp(14), dp(6))
            background = Ui.round(if (filled) p.green else if (on) p.chipOn else p.chip, 16)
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
        topBar("wpass")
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
            showChat(c.optString("id"), c.optString("name"))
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
            val row = LinearLayout(this@MainActivity).apply {
                gravity = Gravity.CENTER_VERTICAL
                setPadding(dp(16), dp(10), dp(16), dp(10))
            }
            row.addView(Ui.avatar(this@MainActivity, if (c.optString("id").isEmpty()) "∑" else name), LinearLayout.LayoutParams(dp(50), dp(50)))
            val mid = LinearLayout(this@MainActivity).apply { orientation = LinearLayout.VERTICAL; setPadding(dp(14), 0, dp(8), 0) }
            mid.addView(Ui.text(this@MainActivity, name, 17f, p.text, bold = true).apply { maxLines = 1; ellipsize = TextUtils.TruncateAt.END })
            mid.addView(Ui.text(this@MainActivity, when (unread) {
                0 -> "No new messages"; 1 -> "1 unread message"; else -> "$unread unread messages"
            }, 14f, p.sub).apply { maxLines = 1 })
            row.addView(mid, LinearLayout.LayoutParams(0, WRAP, 1f))
            val right = LinearLayout(this@MainActivity).apply { orientation = LinearLayout.VERTICAL; gravity = Gravity.END }
            right.addView(Ui.text(this@MainActivity, Ui.shortTime(c.optString("last_at")), 12f, if (unread > 0) p.badge else p.sub))
            if (unread > 0) right.addView(Ui.text(this@MainActivity, if (unread > 99) "99+" else "$unread", 12f, p.badgeText, bold = true).apply {
                gravity = Gravity.CENTER
                minWidth = dp(20); minHeight = dp(20)
                setPadding(dp(6), 0, dp(6), 0)
                background = Ui.round(p.badge, 10)
            }, LinearLayout.LayoutParams(WRAP, WRAP).apply { topMargin = dp(4); gravity = Gravity.END })
            row.addView(right)
            return row
        }
    }

    // ---------------------------------------------------------------- one chat: summarize + ask

    private fun showChat(id: String, name: String) {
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

        var scope = "unread"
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
                setPadding(dp(10), dp(7), dp(10), dp(7))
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
            bubble("Summarize · $label", out = true)
            val card = SummaryCard(this) { v -> scrollToView(scroll, v) }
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
            val views = labels.map { (k, l) -> chip(l, scope == k) { scope = k; history.clear(); thread.removeAllViews(); drawChips() } } +
                chip("Summarize", false, filled = true) { summarize(labels.first { it.first == scope }.second.lowercase()) }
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
            background = Ui.round(p.bubbleIn, 24)
            setPadding(dp(18), dp(10), dp(18), dp(10))
        }
        fun send() {
            val q = input.text.toString().trim()
            if (q.isEmpty()) return
            input.setText("")
            val req = scopeJson().put("question", q).put("history",
                JSONArray(history.map { JSONObject().put("q", it.first).put("a", it.second) })).toString()
            ask(q, { Mobile.ask(req) }, q)
        }
        val sendBtn = Ui.text(this, "➤", 18f, 0xFFFFFFFF.toInt()).apply {
            gravity = Gravity.CENTER
            background = android.graphics.drawable.GradientDrawable().apply { shape = android.graphics.drawable.GradientDrawable.OVAL; setColor(p.green) }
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
        bubble("Pick a range, tap Summarize, or ask anything about these messages.", out = false)
        body.removeAllViews(); body.addView(col)
    }

    // ---------------------------------------------------------------- briefs

    private fun showBriefs() {
        val list = LinearLayout(this).apply { orientation = LinearLayout.VERTICAL; setPadding(dp(8), dp(8), dp(8), dp(16)) }
        val scroll = ScrollView(this).apply { setBackgroundColor(p.wallpaper); addView(list) }
        fun render(s: String) {
            list.removeAllViews()
            val a = JSONArray(s)
            if (a.length() == 0) list.addView(Ui.text(this, "No briefs yet. One is written each morning while the phone charges.", 14f, p.sub).apply {
                gravity = Gravity.CENTER; setPadding(dp(24), dp(48), dp(24), 0)
            })
            for (i in 0 until a.length()) {
                val b = a.getJSONObject(i)
                list.addView(Ui.text(this, Ui.dayLabel(b.optString("day")), 12.5f, p.sub).apply {
                    setPadding(dp(10), dp(4), dp(10), dp(4))
                    background = Ui.round(p.dateChip, 8)
                }, LinearLayout.LayoutParams(WRAP, WRAP).apply { gravity = Gravity.CENTER_HORIZONTAL; topMargin = dp(12); bottomMargin = dp(6) })
                list.addView(Ui.text(this, Ui.md(b.optString("text")), 15.5f, p.text).apply {
                    setTextIsSelectable(true)
                    setLineSpacing(0f, 1.12f)
                    setPadding(dp(12), dp(8), dp(12), dp(8))
                    background = Ui.bubble(p.bubbleIn, false)
                }, LinearLayout.LayoutParams(MATCH, WRAP).apply { marginEnd = dp(32) })
            }
        }
        fun load() = Core.run({ Mobile.briefs() }) { r -> r.onSuccess { render(it) }.onFailure { err(it) } }
        val now = Ui.text(this, "Write now", 15f, p.green, bold = true).apply {
            setPadding(dp(12), dp(8), dp(12), dp(8))
            setOnClickListener {
                toast("Catching up and writing the brief…")
                Core.run({ Mobile.briefNow() }) { r -> r.onFailure { err(it) }; load() }
            }
        }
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

        fun section(title: String) = col.addView(Ui.text(this, title, 14f, p.green, bold = true).apply { setPadding(dp(20), dp(20), dp(20), dp(6)) })
        fun field(label: String, value: String, hint: String = "", type: Int = InputType.TYPE_CLASS_TEXT): EditText {
            col.addView(Ui.text(this, label, 13f, p.sub).apply { setPadding(dp(20), dp(8), dp(20), 0) })
            val e = EditText(this).apply {
                setText(value); this.hint = hint; inputType = type; isSingleLine = true
                setTextColor(p.text); setHintTextColor(p.sub); textSize = 16f
                background = Ui.round(p.field, 10)
                setPadding(dp(14), dp(10), dp(14), dp(10))
            }
            col.addView(e, LinearLayout.LayoutParams(MATCH, WRAP).apply { setMargins(dp(20), dp(4), dp(20), 0) })
            return e
        }
        fun button(label: String, click: () -> Unit) = col.addView(Ui.text(this, label, 15f, 0xFFFFFFFF.toInt(), bold = true).apply {
            gravity = Gravity.CENTER
            setPadding(dp(16), dp(12), dp(16), dp(12))
            background = Ui.round(p.green, 24)
            setOnClickListener { click() }
        }, LinearLayout.LayoutParams(MATCH, WRAP).apply { setMargins(dp(20), dp(16), dp(20), 0) })
        fun row(title: String, subtitle: String, click: () -> Unit) = col.addView(LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            setPadding(dp(20), dp(12), dp(20), dp(12))
            addView(Ui.text(this@MainActivity, title, 16f, p.text))
            addView(Ui.text(this@MainActivity, subtitle, 13f, p.sub))
            setOnClickListener { click() }
        })

        section("AI provider (OpenAI-compatible; Groq free tier by default)")
        val url = field("Base URL", s.optString("base_url"), "https://api.openai.com/v1", InputType.TYPE_CLASS_TEXT or InputType.TYPE_TEXT_VARIATION_URI)
        val model = field("Model", s.optString("model"), "e.g. gpt-4o-mini")
        val key = field("API key", "", if (s.optBoolean("key_set")) "•••••••• saved" else "paste key",
            InputType.TYPE_CLASS_TEXT or InputType.TYPE_TEXT_VARIATION_PASSWORD)
        val ctx = field("Max tokens per request (8000 on Groq free)", s.optInt("context_tokens", 8000).toString(), "", InputType.TYPE_CLASS_NUMBER)
        val at = field("Brief time (while charging)", s.optString("brief_at", "06:00"), "HH:MM", InputType.TYPE_CLASS_DATETIME)
        val reasoning = field("Reasoning effort (reasoning models only)", s.optString("reasoning_effort"), "blank, low, medium or high")
        button("Save") {
            val o = JSONObject().put("base_url", url.text.toString().trim()).put("model", model.text.toString().trim())
                .put("api_key", key.text.toString().trim()).put("brief_at", at.text.toString().trim())
                .put("reasoning_effort", reasoning.text.toString().trim().lowercase())
                .put("context_tokens", ctx.text.toString().toIntOrNull() ?: 8000)
            runCatching { Mobile.saveSettings(o.toString()) }.onSuccess { toast("Saved"); key.setText("") }.onFailure { err(it) }
        }

        section("Sync while charging")
        val pm = getSystemService(PowerManager::class.java)
        val exempt = pm.isIgnoringBatteryOptimizations(packageName)
        row(if (exempt) "Allowed" else "Allow syncing while charging",
            if (exempt) "wpass connects only while the phone charges; no battery cost." else "Needed so Android lets wpass start its charging sync.") {
            if (!exempt) startActivity(Intent(Settings.ACTION_REQUEST_IGNORE_BATTERY_OPTIMIZATIONS, Uri.parse("package:$packageName")))
        }

        val aiLeft = JSONObject(Mobile.status()).optInt("ai_requests_left", -1)
        if (aiLeft >= 0) col.addView(Ui.text(this, "$aiLeft AI requests left today", 13f, p.sub).apply { setPadding(dp(20), dp(10), dp(20), 0) })

        section("Linked device")
        val st = JSONObject(Mobile.status())
        row(if (st.optBoolean("paired")) "Linked to WhatsApp" else "Not linked", if (st.optBoolean("connected")) "Connected now" else "Connects only when needed") {
            if (!st.optBoolean("paired")) showLink()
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
                getSystemService(ClipboardManager::class.java).setPrimaryClip(ClipData.newPlainText("wpass report", report))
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
        topBar("Link wpass")
        val col = LinearLayout(this).apply { orientation = LinearLayout.VERTICAL; setPadding(dp(24), dp(16), dp(24), dp(24)); setBackgroundColor(p.bg) }
        col.addView(Ui.text(this, "wpass reads your messages as a linked device, like WhatsApp Web, and keeps them only on this phone.", 15f, p.sub))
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
        val go = Ui.text(this, "Get linking code", 15f, 0xFFFFFFFF.toInt(), bold = true).apply {
            gravity = Gravity.CENTER
            setPadding(dp(16), dp(12), dp(16), dp(12))
            background = Ui.round(p.green, 24)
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
                        "Link with phone number instead, then enter the code above. Keep wpass open until it says Linked."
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
