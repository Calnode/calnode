package db_test

import (
	"database/sql"
	"os"
	"testing"

	"github.com/calnode/calnode/internal/db"
	"github.com/pressly/goose/v3"
)

// migrateBeforePhoneQuestions starts from the schema before 00078 and seeds an event type
// with a question and a booking that answered it.
func migrateBeforePhoneQuestions(t *testing.T) *sql.DB {
	t.Helper()
	database, err := db.Open("sqlite://:memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	goose.SetBaseFS(os.DirFS("."))
	if err := goose.SetDialect("sqlite3"); err != nil {
		t.Fatal(err)
	}
	if err := goose.UpTo(database, "migrations", 77); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO users (id,email,name) VALUES ('owner','owner@example.com','Owner')`,
		`INSERT INTO event_types (id,user_id,slug,name,duration_minutes) VALUES ('et','owner','intro','Intro',30)`,
		`INSERT INTO event_type_questions (id,event_type_id,label,type,options,required,position) VALUES ('q-text','et','Company','text',NULL,1,0)`,
		`INSERT INTO event_type_questions (id,event_type_id,label,type,options,required,position) VALUES ('q-sel','et','Source','select','["Web","Friend"]',0,1)`,
		`INSERT INTO bookings (id,event_type_id,host_id,start_at,end_at) VALUES ('b','et','owner','2026-12-02T10:00:00Z','2026-12-02T10:30:00Z')`,
		`INSERT INTO booking_answers (id,booking_id,question_id,value) VALUES ('a-text','b','q-text','Acme')`,
		`INSERT INTO booking_answers (id,booking_id,question_id,value) VALUES ('a-sel','b','q-sel','Web')`,
	} {
		if _, err := database.Exec(q); err != nil {
			t.Fatalf("seed %q: %v", q, err)
		}
	}
	return database
}

// 00078 rebuilds event_type_questions to widen its type CHECK. booking_answers references
// it with ON DELETE CASCADE, so a rebuild with foreign keys on would delete every answer.
// Existing questions and answers must come through untouched, and the foreign keys must
// still hold afterwards.
func TestMigrate_phoneQuestionTypeKeepsQuestionsAndAnswers(t *testing.T) {
	database := migrateBeforePhoneQuestions(t)
	if err := db.Migrate(database); err != nil {
		t.Fatal(err)
	}

	var n int
	if err := database.QueryRow(`SELECT COUNT(*) FROM booking_answers WHERE booking_id = 'b'`).Scan(&n); err != nil || n != 2 {
		t.Fatalf("answers after the rebuild: %d (%v); want both kept", n, err)
	}
	var label, qtype, opts string
	var required, position int
	if err := database.QueryRow(`SELECT label, type, options, required, position FROM event_type_questions WHERE id = 'q-sel'`).
		Scan(&label, &qtype, &opts, &required, &position); err != nil {
		t.Fatal(err)
	}
	if label != "Source" || qtype != "select" || opts != `["Web","Friend"]` || required != 0 || position != 1 {
		t.Errorf("q-sel changed: %q %q %q %d %d", label, qtype, opts, required, position)
	}

	// The new type and columns are accepted; an unknown type is still refused.
	if _, err := database.Exec(`INSERT INTO event_type_questions (id,event_type_id,label,type,default_country_code) VALUES ('q-ph','et','Phone','phone','+48')`); err != nil {
		t.Fatalf("phone question: %v", err)
	}
	if _, err := database.Exec(`INSERT INTO event_type_questions (id,event_type_id,label,type) VALUES ('q-bad','et','Bad','date')`); err == nil || !db.IsCheckViolation(err) {
		t.Errorf("an unknown type should still violate the CHECK, got %v", err)
	}
	if _, err := database.Exec(`INSERT INTO booking_answers (id,booking_id,question_id,value,raw_value) VALUES ('a-ph','b','q-ph','+48600100200','600 100 200')`); err != nil {
		t.Fatalf("answer with raw_value: %v", err)
	}

	// Foreign keys survived the rebuild: nothing dangling, and the cascade still works.
	rows, err := database.Query(`PRAGMA foreign_key_check`)
	if err != nil {
		t.Fatal(err)
	}
	if rows.Next() {
		t.Error("foreign_key_check reports violations after the rebuild")
	}
	rows.Close()
	if _, err := database.Exec(`DELETE FROM event_type_questions WHERE id = 'q-text'`); err != nil {
		t.Fatal(err)
	}
	if err := database.QueryRow(`SELECT COUNT(*) FROM booking_answers WHERE id = 'a-text'`).Scan(&n); err != nil || n != 0 {
		t.Errorf("deleting a question should still cascade to its answers; %d left", n)
	}
}

// The down step turns phone questions into text ones (an older binary doesn't know the
// type) and drops the two columns, keeping the answers.
func TestMigrate_phoneQuestionTypeDown(t *testing.T) {
	database := migrateBeforePhoneQuestions(t)
	if err := db.Migrate(database); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO event_type_questions (id,event_type_id,label,type,default_country_code) VALUES ('q-ph','et','Phone','phone','+48')`,
		`INSERT INTO booking_answers (id,booking_id,question_id,value,raw_value) VALUES ('a-ph','b','q-ph','+48600100200','600 100 200')`,
	} {
		if _, err := database.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if err := goose.DownTo(database, "migrations", 77); err != nil {
		t.Fatal(err)
	}
	var qtype, value string
	if err := database.QueryRow(`SELECT q.type, a.value FROM booking_answers a JOIN event_type_questions q ON q.id = a.question_id WHERE a.id = 'a-ph'`).
		Scan(&qtype, &value); err != nil {
		t.Fatal(err)
	}
	if qtype != "text" || value != "+48600100200" {
		t.Errorf("after down: type %q, value %q; want text and the E.164 value", qtype, value)
	}
}
