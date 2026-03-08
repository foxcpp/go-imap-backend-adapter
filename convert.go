package adapter

import (
	"fmt"
	"io"
	"net/textproto"
	"strings"

	"github.com/emersion/go-imap"
	imapv2 "github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapserver"
)

// convertFlagsToV1 converts v2 flags to v1 string flags.
func convertFlagsToV1(v2flags []imapv2.Flag) []string {
	flags := make([]string, len(v2flags))
	for i, f := range v2flags {
		flags[i] = string(f)
	}
	return flags
}

// convertFlagsToV2 converts v1 string flags to v2 flags.
func convertFlagsToV2(v1flags []string) []imapv2.Flag {
	flags := make([]imapv2.Flag, len(v1flags))
	for i, f := range v1flags {
		flags[i] = imapv2.Flag(f)
	}
	return flags
}

// convertNumSet converts v2 NumSet to v1 SeqSet and uid bool.
func convertNumSet(numSet imapv2.NumSet) (uid bool, seqset *imap.SeqSet) {
	seqset = new(imap.SeqSet)

	switch ns := numSet.(type) {
	case imapv2.SeqSet:
		uid = false
		for _, r := range ns {
			seqset.Set = append(seqset.Set, imap.Seq{Start: r.Start, Stop: r.Stop})
		}
	case imapv2.UIDSet:
		uid = true
		for _, r := range ns {
			seqset.Set = append(seqset.Set, imap.Seq{Start: uint32(r.Start), Stop: uint32(r.Stop)})
		}
	}

	return
}

// convertSelectData converts v1 MailboxStatus to v2 SelectData.
func convertSelectData(status *imap.MailboxStatus) *imapv2.SelectData {
	data := &imapv2.SelectData{
		Flags:             convertFlagsToV2(status.Flags),
		PermanentFlags:    convertFlagsToV2(status.PermanentFlags),
		NumMessages:       status.Messages,
		NumRecent:         status.Recent,
		FirstUnseenSeqNum: status.UnseenSeqNum,
		UIDNext:           imapv2.UID(status.UidNext),
		UIDValidity:       status.UidValidity,
	}
	return data
}

// convertMailboxAttrs converts v1 mailbox attributes to v2.
func convertMailboxAttrs(v1attrs []string) []imapv2.MailboxAttr {
	attrs := make([]imapv2.MailboxAttr, len(v1attrs))
	for i, a := range v1attrs {
		attrs[i] = imapv2.MailboxAttr(a)
	}
	return attrs
}

// convertStatusOptions converts v2 StatusOptions to v1 StatusItems.
func convertStatusOptions(options *imapv2.StatusOptions) []imap.StatusItem {
	var items []imap.StatusItem

	if options.NumMessages {
		items = append(items, imap.StatusMessages)
	}
	if options.NumRecent {
		items = append(items, imap.StatusRecent)
	}
	if options.UIDNext {
		items = append(items, imap.StatusUidNext)
	}
	if options.UIDValidity {
		items = append(items, imap.StatusUidValidity)
	}
	if options.NumUnseen {
		items = append(items, imap.StatusUnseen)
	}
	if options.AppendLimit {
		items = append(items, imap.StatusAppendLimit)
	}
	// NumDeleted and Size are not supported in v1

	return items
}

// convertStatusData converts v1 MailboxStatus to v2 StatusData.
func convertStatusData(status *imap.MailboxStatus, options *imapv2.StatusOptions) *imapv2.StatusData {
	data := &imapv2.StatusData{
		Mailbox:     status.Name,
		UIDNext:     imapv2.UID(status.UidNext),
		UIDValidity: status.UidValidity,
	}

	if options.NumMessages {
		val := status.Messages
		data.NumMessages = &val
	}
	if options.NumRecent {
		val := status.Recent
		data.NumRecent = &val
	}
	if options.NumUnseen {
		val := status.Unseen
		data.NumUnseen = &val
	}
	if options.AppendLimit && status.AppendLimit != 0 {
		val := status.AppendLimit
		data.AppendLimit = &val
	}

	return data
}

// convertFetchOptions converts v2 FetchOptions to v1 FetchItems.
func convertFetchOptions(options *imapv2.FetchOptions) []imap.FetchItem {
	var items []imap.FetchItem

	// Always fetch UID for proper message mapping
	items = append(items, imap.FetchUid)

	if options.Flags {
		items = append(items, imap.FetchFlags)
	}
	if options.InternalDate {
		items = append(items, imap.FetchInternalDate)
	}
	if options.RFC822Size {
		items = append(items, imap.FetchRFC822Size)
	}
	if options.Envelope {
		items = append(items, imap.FetchEnvelope)
	}
	if options.BodyStructure != nil {
		if options.BodyStructure.Extended {
			items = append(items, imap.FetchBodyStructure)
		} else {
			items = append(items, imap.FetchBody)
		}
	}

	// Convert body sections
	for _, section := range options.BodySection {
		items = append(items, bodySectionToFetchItem(section))
	}

	return items
}

// bodySectionToFetchItem converts v2 FetchItemBodySection to v1 FetchItem string.
func bodySectionToFetchItem(section *imapv2.FetchItemBodySection) imap.FetchItem {
	var sb strings.Builder

	if section.Peek {
		sb.WriteString("BODY.PEEK[")
	} else {
		sb.WriteString("BODY[")
	}

	// Part numbers: "1.2.3"
	for i, p := range section.Part {
		if i > 0 {
			sb.WriteByte('.')
		}
		fmt.Fprintf(&sb, "%d", p)
	}

	// Specifier
	if len(section.Part) > 0 && section.Specifier != "" {
		sb.WriteByte('.')
	}
	sb.WriteString(string(section.Specifier))

	// Header fields
	if len(section.HeaderFields) > 0 {
		sb.WriteString(".FIELDS (")
		sb.WriteString(strings.Join(section.HeaderFields, " "))
		sb.WriteString(")")
	} else if len(section.HeaderFieldsNot) > 0 {
		sb.WriteString(".FIELDS.NOT (")
		sb.WriteString(strings.Join(section.HeaderFieldsNot, " "))
		sb.WriteString(")")
	}

	sb.WriteByte(']')

	// Partial
	if section.Partial != nil {
		fmt.Fprintf(&sb, "<%d.%d>", section.Partial.Offset, section.Partial.Size)
	}

	return imap.FetchItem(sb.String())
}

// writeV1MessageToV2 writes a v1 Message to a v2 FetchResponseWriter.
func writeV1MessageToV2(w *imapserver.FetchResponseWriter, msg *imap.Message, options *imapv2.FetchOptions) error {
	// Write UID if requested
	if options.UID {
		w.WriteUID(imapv2.UID(msg.Uid))
	}

	// Write flags
	if options.Flags && msg.Flags != nil {
		w.WriteFlags(convertFlagsToV2(msg.Flags))
	}

	// Write internal date
	if options.InternalDate && !msg.InternalDate.IsZero() {
		w.WriteInternalDate(msg.InternalDate)
	}

	// Write RFC822 size
	if options.RFC822Size {
		w.WriteRFC822Size(int64(msg.Size))
	}

	// Write envelope
	if options.Envelope && msg.Envelope != nil {
		w.WriteEnvelope(convertEnvelope(msg.Envelope))
	}

	// Write body structure
	if options.BodyStructure != nil && msg.BodyStructure != nil {
		bs := convertBodyStructure(msg.BodyStructure)
		w.WriteBodyStructure(bs)
	}

	// Write body sections
	for secName, literal := range msg.Body {
		section := convertBodySectionName(secName)

		// Read all bytes from literal
		buf, err := io.ReadAll(literal)
		if err != nil {
			return err
		}

		// Write to response
		bw := w.WriteBodySection(section, int64(len(buf)))
		if _, err := bw.Write(buf); err != nil {
			return err
		}
		if err := bw.Close(); err != nil {
			return err
		}
	}

	return nil
}

// convertEnvelope converts v1 Envelope to v2.
func convertEnvelope(v1env *imap.Envelope) *imapv2.Envelope {
	if v1env == nil {
		return nil
	}

	return &imapv2.Envelope{
		Date:      v1env.Date,
		Subject:   v1env.Subject,
		From:      convertAddresses(v1env.From),
		Sender:    convertAddresses(v1env.Sender),
		ReplyTo:   convertAddresses(v1env.ReplyTo),
		To:        convertAddresses(v1env.To),
		Cc:        convertAddresses(v1env.Cc),
		Bcc:       convertAddresses(v1env.Bcc),
		InReplyTo: parseMsgIdList(v1env.InReplyTo),
		MessageID: parseMsgId(v1env.MessageId),
	}
}

// convertAddresses converts v1 addresses to v2.
func convertAddresses(v1addrs []*imap.Address) []imapv2.Address {
	if v1addrs == nil {
		return nil
	}
	addrs := make([]imapv2.Address, len(v1addrs))
	for i, a := range v1addrs {
		addrs[i] = convertAddress(a)
	}
	return addrs
}

// convertAddress converts a single v1 Address to v2.
func convertAddress(a *imap.Address) imapv2.Address {
	if a == nil {
		return imapv2.Address{}
	}
	return imapv2.Address{
		Name:    a.PersonalName,
		Mailbox: a.MailboxName,
		Host:    a.HostName,
	}
}

// parseMsgIdList parses a message-id list string into individual message IDs.
func parseMsgIdList(s string) []string {
	if s == "" {
		return nil
	}
	// Simple parsing: split by whitespace and remove angle brackets
	fields := strings.Fields(s)
	result := make([]string, 0, len(fields))
	for _, f := range fields {
		id := parseMsgId(f)
		if id != "" {
			result = append(result, id)
		}
	}
	return result
}

// parseMsgId extracts a message ID from a string (removing angle brackets).
func parseMsgId(s string) string {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "<")
	s = strings.TrimSuffix(s, ">")
	return s
}

// convertBodyStructure converts v1 BodyStructure to v2.
func convertBodyStructure(v1bs *imap.BodyStructure) imapv2.BodyStructure {
	if v1bs == nil {
		return nil
	}

	// Multipart?
	if len(v1bs.Parts) > 0 {
		mp := &imapv2.BodyStructureMultiPart{
			Subtype: v1bs.MIMESubType,
		}
		for _, part := range v1bs.Parts {
			mp.Children = append(mp.Children, convertBodyStructure(part))
		}
		if v1bs.Extended {
			mp.Extended = &imapv2.BodyStructureMultiPartExt{
				Params:      v1bs.Params,
				Disposition: convertDisposition(v1bs),
				Language:    v1bs.Language,
				Location:    joinLocation(v1bs.Location),
			}
		}
		return mp
	}

	// Single part
	sp := &imapv2.BodyStructureSinglePart{
		Type:        v1bs.MIMEType,
		Subtype:     v1bs.MIMESubType,
		Params:      v1bs.Params,
		ID:          v1bs.Id,
		Description: v1bs.Description,
		Encoding:    v1bs.Encoding,
		Size:        v1bs.Size,
	}

	// Text part
	if strings.EqualFold(v1bs.MIMEType, "text") {
		sp.Text = &imapv2.BodyStructureText{NumLines: int64(v1bs.Lines)}
	}

	// Message/rfc822 part
	if strings.EqualFold(v1bs.MIMEType, "message") && strings.EqualFold(v1bs.MIMESubType, "rfc822") {
		sp.MessageRFC822 = &imapv2.BodyStructureMessageRFC822{
			Envelope:      convertEnvelope(v1bs.Envelope),
			BodyStructure: convertBodyStructure(v1bs.BodyStructure),
			NumLines:      int64(v1bs.Lines),
		}
	}

	// Extended data
	if v1bs.Extended {
		sp.Extended = &imapv2.BodyStructureSinglePartExt{
			Disposition: convertDisposition(v1bs),
			Language:    v1bs.Language,
			Location:    joinLocation(v1bs.Location),
		}
	}

	return sp
}

// joinLocation joins v1 Location []string to v2 Location string.
func joinLocation(locs []string) string {
	if len(locs) == 0 {
		return ""
	}
	if len(locs) == 1 {
		return locs[0]
	}
	// Multiple locations - join with space
	return strings.Join(locs, " ")
}

// convertDisposition converts v1 disposition to v2.
func convertDisposition(v1bs *imap.BodyStructure) *imapv2.BodyStructureDisposition {
	if v1bs.Disposition == "" {
		return nil
	}
	return &imapv2.BodyStructureDisposition{
		Value:  v1bs.Disposition,
		Params: v1bs.DispositionParams,
	}
}

// convertBodySectionName converts v1 BodySectionName to v2 FetchItemBodySection.
func convertBodySectionName(v1sec *imap.BodySectionName) *imapv2.FetchItemBodySection {
	section := &imapv2.FetchItemBodySection{
		Specifier: imapv2.PartSpecifier(v1sec.Specifier),
		Part:      v1sec.Path,
		Peek:      v1sec.Peek,
	}

	// Handle header fields based on NotFields flag
	if v1sec.NotFields {
		section.HeaderFieldsNot = v1sec.Fields
	} else {
		section.HeaderFields = v1sec.Fields
	}

	// Handle partial - v1 uses []int with [offset, length]
	if len(v1sec.Partial) >= 2 {
		section.Partial = &imapv2.SectionPartial{
			Offset: int64(v1sec.Partial[0]),
			Size:   int64(v1sec.Partial[1]),
		}
	}
	return section
}

// convertSearchCriteria converts v2 SearchCriteria to v1.
func convertSearchCriteria(v2crit *imapv2.SearchCriteria) *imap.SearchCriteria {
	if v2crit == nil {
		return &imap.SearchCriteria{}
	}

	v1crit := &imap.SearchCriteria{
		Since:      v2crit.Since,
		Before:     v2crit.Before,
		SentSince:  v2crit.SentSince,
		SentBefore: v2crit.SentBefore,
		Body:       v2crit.Body,
		Text:       v2crit.Text,
	}

	// Convert SeqNum (take first if multiple)
	if len(v2crit.SeqNum) > 0 {
		v1crit.SeqNum = convertSeqSetToV1(v2crit.SeqNum[0])
	}

	// Convert UID (take first if multiple)
	if len(v2crit.UID) > 0 {
		v1crit.Uid = convertUIDSetToV1(v2crit.UID[0])
	}

	// Convert flags
	v1crit.WithFlags = convertFlagsToV1(v2crit.Flag)
	v1crit.WithoutFlags = convertFlagsToV1(v2crit.NotFlag)

	// Convert header
	if len(v2crit.Header) > 0 {
		v1crit.Header = make(textproto.MIMEHeader)
		for _, h := range v2crit.Header {
			v1crit.Header.Add(h.Key, h.Value)
		}
	}

	// Convert size (truncate to uint32)
	if v2crit.Larger > 0 {
		v1crit.Larger = uint32(v2crit.Larger)
	}
	if v2crit.Smaller > 0 {
		v1crit.Smaller = uint32(v2crit.Smaller)
	}

	// Convert NOT
	if len(v2crit.Not) > 0 {
		v1crit.Not = make([]*imap.SearchCriteria, len(v2crit.Not))
		for i, c := range v2crit.Not {
			v1crit.Not[i] = convertSearchCriteria(&c)
		}
	}

	// Convert OR
	if len(v2crit.Or) > 0 {
		v1crit.Or = make([][2]*imap.SearchCriteria, len(v2crit.Or))
		for i, pair := range v2crit.Or {
			v1crit.Or[i] = [2]*imap.SearchCriteria{
				convertSearchCriteria(&pair[0]),
				convertSearchCriteria(&pair[1]),
			}
		}
	}

	return v1crit
}

// convertSeqSetToV1 converts v2 SeqSet to v1 SeqSet.
func convertSeqSetToV1(v2set imapv2.SeqSet) *imap.SeqSet {
	v1set := new(imap.SeqSet)
	for _, r := range v2set {
		v1set.Set = append(v1set.Set, imap.Seq{Start: r.Start, Stop: r.Stop})
	}
	return v1set
}

// convertUIDSetToV1 converts v2 UIDSet to v1 SeqSet.
func convertUIDSetToV1(v2set imapv2.UIDSet) *imap.SeqSet {
	v1set := new(imap.SeqSet)
	for _, r := range v2set {
		v1set.Set = append(v1set.Set, imap.Seq{Start: uint32(r.Start), Stop: uint32(r.Stop)})
	}
	return v1set
}

// convertSearchResults converts v1 search results to v2 SearchData.
func convertSearchResults(results []uint32, uid bool) *imapv2.SearchData {
	data := &imapv2.SearchData{
		Count: uint32(len(results)),
	}

	if len(results) == 0 {
		return data
	}

	// Find min and max
	min := results[0]
	max := results[0]
	for _, n := range results {
		if n < min {
			min = n
		}
		if n > max {
			max = n
		}
	}

	if uid {
		data.Min = min
		data.Max = max

		// Build UIDSet
		var uidSet imapv2.UIDSet
		for _, n := range results {
			uidSet.AddNum(imapv2.UID(n))
		}
		data.All = uidSet
	} else {
		data.Min = min
		data.Max = max

		// Build SeqSet
		var seqSet imapv2.SeqSet
		for _, n := range results {
			seqSet.AddNum(n)
		}
		data.All = seqSet
	}

	return data
}
