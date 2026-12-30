package com.wasl.agent

import android.content.ContentValues
import android.content.Context
import android.database.sqlite.SQLiteDatabase
import android.database.sqlite.SQLiteOpenHelper
import com.wasl.agent.core.ExtractedEvent
import java.util.UUID

data class QueuedEvent(
    val id: Long,
    val eventId: String,
    val sourcePackage: String,
    val notificationText: String,
    val occurredAtMillis: Long,
    val attempts: Int,
)

/**
 * Durable offline queue in SQLite. Chosen over Room to keep the app at zero
 * AndroidX dependencies; the schema is two tables and all access is here.
 * Events are stored UNSIGNED: the signature timestamp/nonce must be fresh at
 * submission (backend ±5m window), so signing happens in the uploader.
 */
class QueueDb(context: Context) : SQLiteOpenHelper(context, "wasl_queue.db", null, 1) {

    override fun onCreate(db: SQLiteDatabase) {
        db.execSQL(
            """CREATE TABLE queue(
                id INTEGER PRIMARY KEY AUTOINCREMENT,
                event_id TEXT NOT NULL UNIQUE,
                content_hash TEXT NOT NULL UNIQUE,
                source_package TEXT NOT NULL,
                notification_text TEXT NOT NULL,
                occurred_at INTEGER NOT NULL,
                attempts INTEGER NOT NULL DEFAULT 0,
                next_attempt_at INTEGER NOT NULL DEFAULT 0,
                status TEXT NOT NULL DEFAULT 'pending',
                last_error TEXT NOT NULL DEFAULT '',
                created_at INTEGER NOT NULL)""",
        )
        db.execSQL(
            """CREATE TABLE sent_hashes(
                content_hash TEXT PRIMARY KEY,
                sent_at INTEGER NOT NULL)""",
        )
    }

    override fun onUpgrade(db: SQLiteDatabase, oldVersion: Int, newVersion: Int) {
        // v1 only; future migrations must preserve queued events.
    }

    /** Returns true if enqueued; false if duplicate (queued or recently sent). */
    @Synchronized
    fun enqueue(event: ExtractedEvent): Boolean {
        val db = writableDatabase
        pruneSentHashes(db)
        db.rawQuery(
            "SELECT 1 FROM sent_hashes WHERE content_hash=?",
            arrayOf(event.contentHash),
        ).use { if (it.moveToFirst()) return false }
        val values = ContentValues().apply {
            put("event_id", "evt_" + UUID.randomUUID().toString().replace("-", ""))
            put("content_hash", event.contentHash)
            put("source_package", event.sourcePackage)
            put("notification_text", event.notificationText)
            put("occurred_at", event.occurredAtMillis)
            put("created_at", System.currentTimeMillis())
        }
        val row = db.insertWithOnConflict("queue", null, values, SQLiteDatabase.CONFLICT_IGNORE)
        if (row == -1L) return false
        enforceCap(db)
        return true
    }

    /** Next due pending event, oldest first. */
    @Synchronized
    fun nextDue(nowMillis: Long): QueuedEvent? {
        readableDatabase.rawQuery(
            """SELECT id,event_id,source_package,notification_text,occurred_at,attempts
               FROM queue WHERE status='pending' AND next_attempt_at<=?
               ORDER BY occurred_at ASC LIMIT 1""",
            arrayOf(nowMillis.toString()),
        ).use { c ->
            if (!c.moveToFirst()) return null
            return QueuedEvent(
                id = c.getLong(0), eventId = c.getString(1),
                sourcePackage = c.getString(2), notificationText = c.getString(3),
                occurredAtMillis = c.getLong(4), attempts = c.getInt(5),
            )
        }
    }

    @Synchronized
    fun markSent(event: QueuedEvent) {
        val db = writableDatabase
        db.delete("queue", "id=?", arrayOf(event.id.toString()))
        // Remember the hash so a reposted notification is not re-sent.
        val hash = com.wasl.agent.core.Extractor.contentHash(
            event.sourcePackage, event.occurredAtMillis, event.notificationText,
        )
        val values = ContentValues().apply {
            put("content_hash", hash)
            put("sent_at", System.currentTimeMillis())
        }
        db.insertWithOnConflict("sent_hashes", null, values, SQLiteDatabase.CONFLICT_REPLACE)
    }

    @Synchronized
    fun markRetry(event: QueuedEvent, nextAttemptAtMillis: Long, error: String) {
        val values = ContentValues().apply {
            put("attempts", event.attempts + 1)
            put("next_attempt_at", nextAttemptAtMillis)
            put("last_error", error.take(300))
        }
        writableDatabase.update("queue", values, "id=?", arrayOf(event.id.toString()))
    }

    /** Permanent failure (non-retryable 4xx): keep for inspection, stop retrying. */
    @Synchronized
    fun markDead(event: QueuedEvent, error: String) {
        val values = ContentValues().apply {
            put("status", "dead")
            put("attempts", event.attempts + 1)
            put("last_error", error.take(300))
        }
        writableDatabase.update("queue", values, "id=?", arrayOf(event.id.toString()))
    }

    @Synchronized
    fun pendingCount(): Int = count("status='pending'")

    @Synchronized
    fun deadCount(): Int = count("status='dead'")

    private fun count(where: String): Int {
        readableDatabase.rawQuery("SELECT COUNT(*) FROM queue WHERE $where", null).use { c ->
            return if (c.moveToFirst()) c.getInt(0) else 0
        }
    }

    private fun pruneSentHashes(db: SQLiteDatabase) {
        val cutoff = System.currentTimeMillis() - SENT_HASH_RETENTION_MS
        db.delete("sent_hashes", "sent_at<?", arrayOf(cutoff.toString()))
    }

    /** A broken backend must not fill the phone: cap rows, dead first. */
    private fun enforceCap(db: SQLiteDatabase) {
        db.execSQL(
            """DELETE FROM queue WHERE status='dead' AND id NOT IN
               (SELECT id FROM queue WHERE status='dead' ORDER BY id DESC LIMIT 100)""",
        )
        db.execSQL(
            """DELETE FROM queue WHERE status='pending' AND id NOT IN
               (SELECT id FROM queue WHERE status='pending' ORDER BY id DESC LIMIT $MAX_PENDING)""",
        )
    }

    companion object {
        const val MAX_PENDING = 1000
        private const val SENT_HASH_RETENTION_MS = 7L * 24 * 60 * 60 * 1000
    }
}
