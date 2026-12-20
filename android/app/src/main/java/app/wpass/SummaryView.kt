package app.wpass

import android.app.Activity
import android.graphics.Typeface
import android.text.SpannableStringBuilder
import android.text.Spanned
import android.text.style.StyleSpan
import android.view.Gravity
import android.view.View
import android.widget.HorizontalScrollView
import android.widget.LinearLayout
import android.widget.ProgressBar
import android.widget.TextView
import java.time.OffsetDateTime
import java.time.ZoneId
import java.time.ZonedDateTime
import java.time.format.DateTimeFormatter
import org.json.JSONArray
import org.json.JSONObject

/**
 * A summary of any length, readable on a phone. "Needs you" is pinned on top;
 * then either By chat (collapsible sections, each a timeline) or Timeline
 * (every chat merged in time order under WhatsApp-style date chips).
 * Partial summaries render as they arrive, so long ones can be read early.
 */
class SummaryCard(private val act: Activity, private val scrollTo: (View) -> Unit) : LinearLayout(act) {
    private val p get() = Ui.p
    private fun dp(v: Int) = Ui.dp(v)

    private var mode = "chats"
    private var sum = JSONObject()
    private var count = 0
    private var done = 0
    private var total = 0
    private var running = true
    private var note = ""
    private val expanded = mutableSetOf<String>()
    private val sectionViews = mutableMapOf<String, View>()

    init {
        orientation = VERTICAL
        setPadding(dp(12), dp(10), dp(12), dp(12))
        background = Ui.bubble(p.bubbleIn, false)
        render()
    }

    fun progress(done: Int, total: Int, partial: JSONObject) {
        this.done = done; this.total = total; sum = partial
        render()
    }

    fun finish(summary: JSONObject?, count: Int, note: String) {
        running = false
        this.count = count
        this.note = note
        summary?.let { sum = it }
        render()
    }

    fun fail(msg: String) {
        running = false
        note = "⚠️ $msg"
        render()
    }

    /** Plain text of what is shown, for follow-up questions' history. */
    fun asText(): String = buildString {
        needs().forEach { append("- [${it.optString("chat")}] ${time(it)} ${it.optString("who")}: ${it.optString("text")}\n") }
        chats().forEach { c ->
            append("## ${c.optString("chat")}\n")
            items(c).forEach { append("- ${time(it)} ${it.optString("who")}: ${it.optString("text")}\n") }
        }
    }

    // ---------------------------------------------------------------- data

    private fun list(a: JSONArray?) = if (a == null) emptyList() else (0 until a.length()).map { a.getJSONObject(it) }
    private fun needs() = list(sum.optJSONArray("needs"))
    private fun chats() = list(sum.optJSONArray("chats"))
    private fun items(c: JSONObject) = list(c.optJSONArray("items"))

    private fun at(it: JSONObject): ZonedDateTime? = runCatching {
        OffsetDateTime.parse(it.optString("at")).atZoneSameInstant(ZoneId.systemDefault())
    }.getOrNull()?.takeIf { it.year > 1 } // Go's zero time means "no time given"

    private fun time(it: JSONObject) = at(it)?.format(DateTimeFormatter.ofPattern("HH:mm")) ?: ""

    // ---------------------------------------------------------------- render

    private fun render() {
        removeAllViews()
        sectionViews.clear()
        val nChats = chats().size

        // Header: title, size, view switch.
        val head = LinearLayout(act).apply { gravity = Gravity.CENTER_VERTICAL }
        val title = LinearLayout(act).apply { orientation = VERTICAL }
        title.addView(Ui.text(act, "Summary", 16f, p.text, bold = true))
        val sub = when {
            running && total > 1 -> "Reading part $done of $total · showing what's ready"
            running -> "Reading messages…"
            else -> "$count messages · $nChats chat${if (nChats == 1) "" else "s"} with updates"
        }
        title.addView(Ui.text(act, sub, 12.5f, p.sub))
        head.addView(title, LayoutParams(0, LayoutParams.WRAP_CONTENT, 1f))
        if (nChats > 0) {
            head.addView(toggle("By chat", "chats"))
            head.addView(toggle("Timeline", "timeline"), LayoutParams(LayoutParams.WRAP_CONTENT, LayoutParams.WRAP_CONTENT).apply { marginStart = dp(6) })
        }
        addView(head)

        if (running) {
            addView(ProgressBar(act, null, android.R.attr.progressBarStyleHorizontal).apply {
                isIndeterminate = total <= 1
                max = maxOf(total, 1); progress = done
            }, LayoutParams(LayoutParams.MATCH_PARENT, dp(10)).apply { topMargin = dp(8) })
        }
        if (note.isNotEmpty()) addView(Ui.text(act, note, 15f, p.text).apply { setPadding(0, dp(10), 0, 0) })

        val needs = needs()
        if (needs.isNotEmpty()) addView(needsBox(needs))

        if (mode == "chats") renderByChat() else renderTimeline()
    }

    private fun toggle(label: String, m: String) = Ui.text(act, label, 12.5f, if (mode == m) p.chipOnText else p.sub, bold = mode == m).apply {
        setPadding(dp(10), dp(4), dp(10), dp(4))
        background = Ui.round(if (mode == m) p.chipOn else p.chip, 12)
        setOnClickListener { if (mode != m) { mode = m; render(); post { scrollTo(this@SummaryCard) } } }
    }

    private fun needsBox(needs: List<JSONObject>) = LinearLayout(act).apply {
        orientation = VERTICAL
        setPadding(dp(10), dp(8), dp(10), dp(8))
        background = Ui.round(p.chipOn, 10)
        addView(Ui.text(act, "Needs you · ${needs.size}", 14f, p.chipOnText, bold = true))
        needs.forEach { n ->
            val chat = n.optString("chat")
            addView(row(n, chat).apply {
                setOnClickListener { // jump to that chat's section
                    mode = "chats"; expanded += chat; render()
                    post { sectionViews[chat]?.let(scrollTo) }
                }
            })
        }
        layoutParams = LayoutParams(LayoutParams.MATCH_PARENT, LayoutParams.WRAP_CONTENT).apply { topMargin = dp(10) }
    }

    private fun renderByChat() {
        val chats = chats()
        if (chats.size > 3) { // jump index for long summaries
            addView(HorizontalScrollView(act).apply {
                isHorizontalScrollBarEnabled = false
                addView(LinearLayout(act).apply {
                    chats.forEach { c ->
                        val name = c.optString("chat")
                        addView(Ui.text(act, "$name · ${items(c).size}", 12.5f, p.sub).apply {
                            setPadding(dp(10), dp(4), dp(10), dp(4))
                            background = Ui.round(p.chip, 12)
                            setOnClickListener { expanded += name; render(); post { sectionViews[name]?.let(scrollTo) } }
                        }, LayoutParams(LayoutParams.WRAP_CONTENT, LayoutParams.WRAP_CONTENT).apply { marginEnd = dp(6) })
                    }
                })
            }, LayoutParams(LayoutParams.MATCH_PARENT, LayoutParams.WRAP_CONTENT).apply { topMargin = dp(10) })
        }
        val totalItems = chats.sumOf { items(it).size }
        chats.forEach { c ->
            val name = c.optString("chat")
            val its = items(c)
            // Short summaries show everything; long ones start collapsed to 3 items per chat.
            val open = totalItems <= 25 || name in expanded
            val section = LinearLayout(act).apply { orientation = VERTICAL; setPadding(0, dp(12), 0, 0) }
            section.addView(LinearLayout(act).apply {
                gravity = Gravity.CENTER_VERTICAL
                addView(Ui.avatar(act, name, 28), LayoutParams(dp(28), dp(28)).apply { marginEnd = dp(8) })
                addView(Ui.text(act, name, 15f, p.text, bold = true).apply { maxLines = 1 }, LayoutParams(0, LayoutParams.WRAP_CONTENT, 1f))
                addView(Ui.text(act, "${its.size} ${if (open) "▾" else "▸"}", 13f, p.sub))
                setOnClickListener { if (name in expanded) expanded -= name else expanded += name; render(); post { sectionViews[name]?.let(scrollTo) } }
            })
            var lastDay = ""
            val shown = if (open) its else its.take(3)
            shown.forEach { it ->
                val day = at(it)?.let { d -> Ui.dayLabel(d.toLocalDate().toString()) } ?: ""
                if (day.isNotEmpty() && day != lastDay && its.any { o -> at(o)?.toLocalDate() != at(its[0])?.toLocalDate() }) {
                    section.addView(Ui.text(act, day, 11.5f, p.sub, bold = true).apply { setPadding(dp(36), dp(6), 0, 0) })
                }
                lastDay = day
                section.addView(row(it, null).apply { setPadding(dp(36), dp(3), 0, dp(3)) })
            }
            if (!open && its.size > 3) section.addView(Ui.text(act, "Show ${its.size - 3} more", 13.5f, p.green, bold = true).apply {
                setPadding(dp(36), dp(4), 0, dp(4))
                setOnClickListener { expanded += name; render(); post { sectionViews[name]?.let(scrollTo) } }
            })
            sectionViews[name] = section
            addView(section)
        }
    }

    private fun renderTimeline() {
        val all = chats().flatMap { c -> items(c).map { it to c.optString("chat") } }
            .sortedBy { (it, _) -> at(it)?.toEpochSecond() ?: Long.MAX_VALUE }
        val multi = chats().size > 1 // one chat: its name is already in the title bar
        var lastDay = ""
        all.forEach { (it, chat) ->
            val day = at(it)?.let { d -> Ui.dayLabel(d.toLocalDate().toString()) } ?: "No time"
            if (day != lastDay) {
                addView(Ui.text(act, day, 12f, p.sub).apply {
                    setPadding(dp(10), dp(3), dp(10), dp(3))
                    background = Ui.round(p.dateChip, 8)
                    if (!p.dark) elevation = dp(1).toFloat()
                }, LayoutParams(LayoutParams.WRAP_CONTENT, LayoutParams.WRAP_CONTENT).apply { gravity = Gravity.CENTER_HORIZONTAL; topMargin = dp(12); bottomMargin = dp(4) })
                lastDay = day
            }
            addView(row(it, if (multi) chat else null).apply { setPadding(0, dp(4), 0, dp(4)) })
        }
    }

    /** One event: optional coloured chat label (like a group sender name), time, "Who: text". */
    private fun row(it: JSONObject, chat: String?): View = LinearLayout(act).apply {
        orientation = VERTICAL
        setPadding(0, dp(6), 0, 0)
        val top = LinearLayout(act).apply { gravity = Gravity.CENTER_VERTICAL }
        if (!chat.isNullOrEmpty()) top.addView(Ui.text(act, chat, 12.5f, Ui.colorFor(chat), bold = true).apply { maxLines = 1 },
            LayoutParams(0, LayoutParams.WRAP_CONTENT, 1f))
        else top.addView(View(act), LayoutParams(0, 0, 1f))
        top.addView(Ui.text(act, time(it), 11.5f, p.sub))
        if (!chat.isNullOrEmpty() || time(it).isNotEmpty()) addView(top)
        val who = it.optString("who")
        val sb = SpannableStringBuilder()
        if (who.isNotEmpty()) {
            sb.append(who).append(": ")
            sb.setSpan(StyleSpan(Typeface.BOLD), 0, who.length + 1, Spanned.SPAN_EXCLUSIVE_EXCLUSIVE)
        }
        sb.append(it.optString("text"))
        addView(TextView(act).apply {
            text = sb
            textSize = 15f
            setTextColor(p.text)
            setLineSpacing(0f, 1.1f)
            setTextIsSelectable(false)
        })
    }
}
