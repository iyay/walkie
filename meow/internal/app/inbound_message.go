package app

import (
	"context"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types/events"

	"walkie/internal/wire"
)

// messageContent reads what a WhatsApp message says: its words, its media, what it quotes and
// whether it was forwarded. The caller adds where it came from and when. Media is only named
// here. It is downloaded later, once the chat is known to be one of walkie's.
func messageContent(cli *whatsmeow.Client, evt *events.Message) wire.InMsg {
	msg := evt.Message
	// The words of a bot are a forward even when the message inside does not say so.
	m := wire.InMsg{Text: messageText(msg), Quoted: quotedID(msg), Forwarded: evt.IsBotForwarded}
	for _, ci := range contextInfos(msg) {
		m.Forwarded = m.Forwarded || ci.GetIsForwarded() || ci.GetForwardingScore() > 0
	}
	if img := msg.GetImageMessage(); img != nil {
		m.Text = img.GetCaption()
		m.Image = func(ctx context.Context) ([]byte, error) { return cli.Download(ctx, img) }
	}
	if au := msg.GetAudioMessage(); au != nil {
		m.Voice = func(ctx context.Context) ([]byte, error) { return cli.Download(ctx, au) }
	}
	if video := msg.GetVideoMessage(); video != nil {
		m.Text = video.GetCaption()
		m.Attachment = &wire.Attachment{Kind: "video", MIME: video.GetMimetype()}
		m.MediaSize = video.GetFileLength()
		m.Media = func(ctx context.Context) ([]byte, error) { return cli.Download(ctx, video) }
	}
	if doc := msg.GetDocumentMessage(); doc != nil {
		m.Text = doc.GetCaption()
		m.Attachment = &wire.Attachment{Kind: "document", Name: doc.GetFileName(), MIME: doc.GetMimetype()}
		m.MediaSize = doc.GetFileLength()
		m.Media = func(ctx context.Context) ([]byte, error) { return cli.Download(ctx, doc) }
	}
	return m
}

// quotedID is the stanza id of the message a reply quotes, whatever kind of message the reply is.
func quotedID(m *waE2E.Message) string {
	for _, ci := range contextInfos(m) {
		if q := ci.GetStanzaID(); q != "" {
			return q
		}
	}
	return ""
}

// contextInfos is what each kind of message says about its quote and about a forward.
func contextInfos(m *waE2E.Message) []*waE2E.ContextInfo {
	return []*waE2E.ContextInfo{
		m.GetExtendedTextMessage().GetContextInfo(),
		m.GetImageMessage().GetContextInfo(),
		m.GetAudioMessage().GetContextInfo(),
		m.GetVideoMessage().GetContextInfo(),
		m.GetDocumentMessage().GetContextInfo(),
	}
}
