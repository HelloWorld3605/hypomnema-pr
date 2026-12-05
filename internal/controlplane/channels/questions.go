package channels

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/channelstore"
)

// A question for the owner is a card (issue #136), as OpenClaw's and Hermes'
// approval cards are: each choice is a button, and a reply to the card
// answers in the owner's own words. Only the owner's press counts, by the id
// of who pressed (MemoryOS: the approver is checked by open_id). A card says
// how its question ended, and then has no buttons.

const (
	answered      = "Answered."
	onlyTheOwner  = "Only the owner answers this."
	questionTitle = "A worker asks"
	// buttonQuestion and buttonOption are what a choice's button carries.
	buttonQuestion = "question"
	buttonOption   = "option"
)

// questions sends the owner's open questions that go out through this
// Channel as cards and closes the cards of questions that ended, on every
// change of the store.
func (cn *conn) questions(ctx context.Context) {
	wake := cn.all.store.Subscribe(ctx)

	for {
		if err := cn.syncQuestions(ctx); err != nil && ctx.Err() == nil {
			cn.all.logger.WarnContext(ctx, "the owner's questions were not brought to a channel",
				slog.String("event", "channels.questions_failed"), slog.String("channel", cn.name), slog.Any("error", err))
		}

		select {
		case <-ctx.Done():
			return
		case <-wake:
		}
	}
}

func (cn *conn) syncQuestions(ctx context.Context) error {
	store := cn.all.store

	ch, err := store.Channel(ctx, cn.name)
	if err != nil || !ch.Enabled {
		// A Channel that was switched off or removed sends nothing.
		return nil
	}

	open, err := store.ListQuestions(ctx, orchestration.QuestionFilter{
		AddressedTo: orchestration.AddressOwner, Status: orchestration.QuestionOpen,
	})
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()

	for _, q := range open {
		if _, err := store.QuestionCardOf(ctx, q.ID); !errors.Is(err, orchestration.ErrNotFound) {
			continue
		}

		// A question goes out through one Channel: the one its Run's chat came in through, else the first.
		if via, err := store.ChannelForRun(ctx, q.RunID); err != nil || via != cn.name {
			continue
		}

		ref, err := cn.conn.SendQuestion(ctx, ch.OwnerID, questionCard(q))
		if err != nil {
			return fmt.Errorf("sending question %s: %w", q.ID, err)
		}

		if err := store.RecordQuestionCard(ctx, channelstore.QuestionCard{
			QuestionID: q.ID, Channel: cn.name, CardID: ref.ID, MessageID: ref.MessageID,
		}); err != nil {
			return err
		}
	}

	cards, err := store.OpenQuestionCards(ctx, cn.name)
	if err != nil {
		return err
	}

	for _, c := range cards {
		q, err := store.GetQuestion(ctx, c.QuestionID)
		if err != nil || q.Status == orchestration.QuestionOpen {
			continue
		}

		ref, err := cn.conn.ReplaceQuestion(ctx, QuestionRef{ID: c.CardID, MessageID: c.MessageID, Seq: c.Seq},
			endedCard(q))
		if err != nil {
			return fmt.Errorf("closing the card of question %s: %w", q.ID, err)
		}

		if err := store.CloseQuestionCard(ctx, c.QuestionID, ref.Seq); err != nil {
			return err
		}
	}

	return nil
}

// questionCard is a question as the owner sees it.
func questionCard(q orchestration.Question) Card {
	card := Card{Title: questionTitle, Tone: ToneAsking, Text: q.Text}

	for i, o := range q.Options {
		card.Buttons = append(card.Buttons, Button{
			Label: o.Label, Value: map[string]string{buttonQuestion: q.ID, buttonOption: fmt.Sprint(i)},
		})
	}

	if len(q.Options) == 0 {
		card.Note = "Reply to this card to answer."
	}

	return card
}

// endedCard is the card of a question that can no longer be answered: it
// says why, as OpenMausBot's cards do.
func endedCard(q orchestration.Question) Card {
	card := Card{Title: questionTitle, Tone: ToneAnswered, Text: q.Text}

	switch {
	case q.Status == orchestration.QuestionCanceled:
		card.Tone = ToneAlert
		card.Note = "Canceled: " + q.CancelReason
	case q.Answer != nil:
		var parts []string

		if q.Answer.Option != nil && *q.Answer.Option >= 0 && *q.Answer.Option < len(q.Options) {
			parts = append(parts, q.Options[*q.Answer.Option].Label)
		}

		if strings.TrimSpace(q.Answer.Text) != "" {
			parts = append(parts, q.Answer.Text)
		}

		card.Note = fmt.Sprintf("Answered by the %s: %s", q.AnsweredBy, strings.Join(parts, " — "))
	default:
		card.Tone = ToneClosed
		card.Note = "Closed."
	}

	return card
}

// press handles a press of a card's button and returns what the person who
// pressed is told. It is called from the connection, which must answer the
// service soon (Lark: within three seconds); an answer is one write.
func (cn *conn) press(ctx context.Context, p Press) string {
	ch, err := cn.all.store.Channel(ctx, cn.name)
	if err != nil || !ch.Enabled {
		return ""
	}

	if p.Operator != ch.OwnerID {
		return onlyTheOwner
	}

	var option int
	if _, err := fmt.Sscan(p.Value[buttonOption], &option); err != nil || p.Value[buttonQuestion] == "" {
		return ""
	}

	said, _ := cn.answer(ctx, p.Value[buttonQuestion], orchestration.Answer{Option: &option}, nil)

	return said
}

// answer records the owner's answer and returns what he is told, and why it
// was not taken. from, when set, is the Channel's message it came in, marked
// done in the write that records it.
func (cn *conn) answer(ctx context.Context, questionID string, a orchestration.Answer,
	from *orchestration.ChannelMessageRef,
) (string, error) {
	if _, err := cn.all.store.AnswerQuestionFrom(ctx, questionID, orchestration.AddressOwner, a, from); err != nil {
		cn.all.logger.InfoContext(ctx, "an answer from a channel was not taken",
			slog.String("event", "channels.answer_refused"),
			slog.String("channel", cn.name), slog.String("question_id", questionID), slog.Any("error", err))

		return "That answer was not taken: " + err.Error(), err
	}

	return answered, nil
}
