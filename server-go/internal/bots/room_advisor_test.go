package bots

import "testing"

func TestAdvisorRoomQuestionDoesNotUseRoomDelta(t *testing.T) {
	log := []RoomLine{
		{Seq: 10, Kind: "human", Text: "old human text"},
		{Seq: 20, Kind: "human", Text: "current human text"},
		{Seq: 30, Kind: "bot", Text: "not the human prompt"},
	}
	if got := roomAdvisorQuestion(log, 10); got != "current human text" {
		t.Fatalf("question was not the newest unread human input: %q", got)
	}
	if got := roomAdvisorQuestion(log, 20); got != "" {
		t.Fatalf("an automated room follow-up reused human history: %q", got)
	}
}
