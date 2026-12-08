package search

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func wordCount(s string) int { return len(strings.Fields(s)) }

func intPtr(v int) *int { return &v }

// ============================================================================
// Core mechanics — plain text fallback (no Markdown headings)
// ============================================================================

func TestMarkdownChunker_PlainTextFallback(t *testing.T) {
	type input struct {
		text      string
		chunkSize int
	}
	type expected struct {
		chunks []Chunk
	}
	tests := []struct {
		name     string
		input    input
		expected expected
	}{
		{
			name:     "empty text returns nil",
			input:    input{text: "", chunkSize: 256},
			expected: expected{chunks: nil},
		},
		{
			name:     "whitespace only returns nil",
			input:    input{text: "   \n\n  \t  ", chunkSize: 256},
			expected: expected{chunks: nil},
		},
		{
			name:  "short text returns single chunk",
			input: input{text: "Hello world.", chunkSize: 256},
			expected: expected{chunks: []Chunk{
				{
					Text:          "Hello world.",
					SnippetOffset: intPtr(0),
				},
			}},
		},
		{
			name: "splits at paragraph boundaries",
			input: input{
				text: `First paragraph.

Second paragraph.`,
				chunkSize: 3,
			},
			expected: expected{chunks: []Chunk{
				{
					Text:          "First paragraph.",
					SnippetOffset: intPtr(0),
				},
				{
					Text:          "Second paragraph.",
					SnippetOffset: intPtr(18),
				},
			}},
		},
		{
			name: "falls through to sentence splitting",
			input: input{
				text:      "First sentence here. Second sentence here. Third sentence here.",
				chunkSize: 4,
			},
			expected: expected{chunks: []Chunk{
				{
					Text:          "First sentence here.",
					SnippetOffset: intPtr(0),
				},
				{
					Text:          "Second sentence here.",
					SnippetOffset: intPtr(21),
				},
				{
					Text:          "Third sentence here.",
					SnippetOffset: intPtr(43),
				},
			}},
		},
		{
			name:  "falls through to word splitting",
			input: input{text: "alpha bravo charlie delta echo foxtrot", chunkSize: 2},
			expected: expected{chunks: []Chunk{
				{
					Text:          "alpha bravo",
					SnippetOffset: intPtr(0),
				},
				{
					Text:          "charlie delta",
					SnippetOffset: intPtr(12),
				},
				{
					Text:          "echo foxtrot",
					SnippetOffset: intPtr(26),
				},
			}},
		},
		{
			name:  "text exactly at chunk size stays as one chunk",
			input: input{text: "one two three four five", chunkSize: 5},
			expected: expected{chunks: []Chunk{
				{
					Text:          "one two three four five",
					SnippetOffset: intPtr(0),
				},
			}},
		},
		{
			name:  "text one token over limit triggers split",
			input: input{text: "one two three four five six", chunkSize: 5},
			expected: expected{chunks: []Chunk{
				{
					Text:          "one two three four five",
					SnippetOffset: intPtr(0),
				},
				{
					Text:          "six",
					SnippetOffset: intPtr(24),
				},
			}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			chunker := &MarkdownChunker{ChunkSize: tt.input.chunkSize, TokenCount: wordCount}
			assert.Equal(t, tt.expected.chunks, chunker.Chunk(tt.input.text))
		})
	}
}

func TestMarkdownChunker_NilTokenCount(t *testing.T) {
	chunker := &MarkdownChunker{ChunkSize: 3, TokenCount: nil}
	assert.Equal(t, []Chunk{
		{
			Text:          "First paragraph.",
			SnippetOffset: intPtr(0),
		},
		{
			Text:          "Second paragraph.",
			SnippetOffset: intPtr(18),
		},
	}, chunker.Chunk(`First paragraph.

Second paragraph.`))
}

// ============================================================================
// Heading ancestor tracking — compact format
// ============================================================================

func TestMarkdownChunker_HeadingAncestors(t *testing.T) {
	doc := `# Title

## Section A

### Sub A1

Content A1 here.

### Sub A2

Content A2 here.

## Section B

Content B here.`

	const sectionA = `## Section A`
	const subsectionA1 = `### Sub A1

Content A1 here.`
	const subsectionA2 = `### Sub A2

Content A2 here.`
	const sectionB = `## Section B

Content B here.`

	chunker := &MarkdownChunker{ChunkSize: 20, TokenCount: wordCount}
	assert.Equal(t, []Chunk{
		{
			Text:          "# Title",
			Metadata:      nil,
			SnippetOffset: intPtr(0),
		},
		{
			Text:          "h1: Title\n" + sectionA,
			Snippet:       sectionA,
			SnippetOffset: intPtr(strings.Index(doc, sectionA)),
			Metadata:      map[string]string{"h1": "Title"},
		},
		{
			Text:          "h1: Title | h2: Section A\n" + subsectionA1,
			Snippet:       subsectionA1,
			SnippetOffset: intPtr(strings.Index(doc, subsectionA1)),
			Metadata:      map[string]string{"h1": "Title", "h2": "Section A"},
		},
		{
			Text:          "h1: Title | h2: Section A\n" + subsectionA2,
			Snippet:       subsectionA2,
			SnippetOffset: intPtr(strings.Index(doc, subsectionA2)),
			Metadata:      map[string]string{"h1": "Title", "h2": "Section A"},
		},
		{
			Text:          "h1: Title\n" + sectionB,
			Snippet:       sectionB,
			SnippetOffset: intPtr(strings.Index(doc, sectionB)),
			Metadata:      map[string]string{"h1": "Title"},
		},
	}, chunker.Chunk(doc))
}

func TestMarkdownChunker_HeadingStackResets(t *testing.T) {
	doc := `# Doc

## A

### A1

Content A1.

## B

### B1

Content B1.`

	const subsectionB1 = `### B1

Content B1.`

	chunker := &MarkdownChunker{ChunkSize: 20, TokenCount: wordCount}
	chunks := chunker.Chunk(doc)

	var found bool
	for _, ch := range chunks {
		if strings.Contains(ch.Text, "Content B1") {
			found = true
			assert.Equal(t, Chunk{
				Text:          "h1: Doc | h2: B\n" + subsectionB1,
				Snippet:       subsectionB1,
				SnippetOffset: intPtr(strings.Index(doc, subsectionB1)),
				Metadata:      map[string]string{"h1": "Doc", "h2": "B"},
			}, ch)
			break
		}
	}
	assert.True(t, found, "should find chunk containing Content B1")
}

// ============================================================================
// Deep nesting — ancestor overhead forces split
// ============================================================================

// This test proves that ancestor prefix overhead is accounted for in the chunk budget.
// The section content (177 words) fits within 190 tokens alone. But the 3-level ancestor
// prefix adds ~15 words, pushing total to ~192 and forcing a split into 2 chunks.
var deepNestedSOP = `# Airline Standard Operating Procedures

## Customer Service Department

### Complaint Handling Process

#### Written Complaint Response

All written complaints received via email or postal mail must be acknowledged within 24 hours of receipt. The acknowledgment must include the complaint reference number, the name of the assigned case handler, and an estimated response timeline. For complaints involving safety concerns, the acknowledgment must also include contact information for the safety department and a statement that the matter has been flagged for priority review.

The case handler must review all relevant documentation including booking records, flight logs, crew reports, and any previous correspondence with the customer. A detailed response must be drafted within 5 business days addressing each specific concern raised by the customer. The response must reference specific policies and procedures that were followed, explain any deviations from standard practice, and outline corrective actions taken or planned.

If the complaint requires compensation, the case handler must follow the compensation guidelines in section 4.2. Compensation offers must be approved by a supervisor before being communicated to the customer. The complete complaint file must be retained for a minimum of 3 years from the date of resolution.`

func TestMarkdownChunker_DeepNesting_AncestorOverheadForcesSplit(t *testing.T) {
	const department = `## Customer Service Department`
	const complaints = `### Complaint Handling Process`
	const writtenResponse = `#### Written Complaint Response

All written complaints received via email or postal mail must be acknowledged within 24 hours of receipt. The acknowledgment must include the complaint reference number, the name of the assigned case handler, and an estimated response timeline. For complaints involving safety concerns, the acknowledgment must also include contact information for the safety department and a statement that the matter has been flagged for priority review.

The case handler must review all relevant documentation including booking records, flight logs, crew reports, and any previous correspondence with the customer. A detailed response must be drafted within 5 business days addressing each specific concern raised by the customer. The response must reference specific policies and procedures that were followed, explain any deviations from standard practice, and outline corrective actions taken or planned.`
	const ancestors = "h1: Airline Standard Operating Procedures | " +
		"h2: Customer Service Department | h3: Complaint Handling Process\n"
	const compensation = `If the complaint requires compensation, the case handler must follow the compensation guidelines in section 4.2. Compensation offers must be approved by a supervisor before being communicated to the customer. The complete complaint file must be retained for a minimum of 3 years from the date of resolution.`

	chunker := &MarkdownChunker{ChunkSize: 190, TokenCount: wordCount}
	chunks := chunker.Chunk(deepNestedSOP)

	assert.Equal(t, []Chunk{
		{
			Text:          "# Airline Standard Operating Procedures",
			Metadata:      nil,
			SnippetOffset: intPtr(0),
		},
		{
			Text:          "h1: Airline Standard Operating Procedures\n" + department,
			Snippet:       department,
			SnippetOffset: intPtr(strings.Index(deepNestedSOP, department)),
			Metadata:      map[string]string{"h1": "Airline Standard Operating Procedures"},
		},
		{
			Text: "h1: Airline Standard Operating Procedures | " +
				"h2: Customer Service Department\n" + complaints,
			Snippet:       complaints,
			SnippetOffset: intPtr(strings.Index(deepNestedSOP, complaints)),
			Metadata: map[string]string{
				"h1": "Airline Standard Operating Procedures",
				"h2": "Customer Service Department",
			},
		},
		{
			Text:          ancestors + writtenResponse,
			Snippet:       writtenResponse,
			SnippetOffset: intPtr(strings.Index(deepNestedSOP, writtenResponse)),
			Metadata: map[string]string{
				"h1": "Airline Standard Operating Procedures",
				"h2": "Customer Service Department",
				"h3": "Complaint Handling Process",
			},
		},
		{
			Text:          ancestors + compensation,
			Snippet:       compensation,
			SnippetOffset: intPtr(strings.Index(deepNestedSOP, compensation)),
			Metadata: map[string]string{
				"h1": "Airline Standard Operating Procedures",
				"h2": "Customer Service Department",
				"h3": "Complaint Handling Process",
			},
		},
	}, chunks)
}

// ============================================================================
// Realistic airline SOP
// ============================================================================

var airlineSOP = `# Airline Customer Service Standard Operating Procedures

## 1. Flight Rebooking and Schedule Changes

When a customer requests to change their flight, follow these steps in order. First, verify the customer's identity by confirming their booking reference, full name, and email address on file. Never proceed with any changes without positive identity verification.

Check the booking status. Only confirmed bookings are eligible for rebooking. Cancelled bookings must be reinstated first through a separate process. Checked-in bookings can be rebooked but the customer must be informed that their check-in will be voided and they will need to check in again.

For same-day changes, check seat availability on the requested flight. If seats are available in the same cabin class, process the change with no fare difference for Gold and Platinum frequent flyer members. Silver and Bronze members pay the published same-day change fee of $75 per passenger per segment. If the customer needs to change to a different cabin class, quote the fare difference plus any applicable change fees.

## 2. Cancellation and Refund Policy

Cancellation requests must be processed according to the fare rules associated with the ticket. Fully refundable tickets (Flex fare) can be cancelled at any time with a full refund to the original payment method. Processing time is 5-7 business days for credit card refunds and 10-14 business days for bank transfers.

## 3. Baggage Handling

When a customer reports missing baggage, create a Property Irregularity Report immediately. Record the flight details, baggage tag numbers, and a description of each missing bag.`

func TestMarkdownChunker_AirlineSOP_256Tokens(t *testing.T) {
	const rebooking = `## 1. Flight Rebooking and Schedule Changes

When a customer requests to change their flight, follow these steps in order. First, verify the customer's identity by confirming their booking reference, full name, and email address on file. Never proceed with any changes without positive identity verification.

Check the booking status. Only confirmed bookings are eligible for rebooking. Cancelled bookings must be reinstated first through a separate process. Checked-in bookings can be rebooked but the customer must be informed that their check-in will be voided and they will need to check in again.

For same-day changes, check seat availability on the requested flight. If seats are available in the same cabin class, process the change with no fare difference for Gold and Platinum frequent flyer members. Silver and Bronze members pay the published same-day change fee of $75 per passenger per segment. If the customer needs to change to a different cabin class, quote the fare difference plus any applicable change fees.`
	const refunds = `## 2. Cancellation and Refund Policy

Cancellation requests must be processed according to the fare rules associated with the ticket. Fully refundable tickets (Flex fare) can be cancelled at any time with a full refund to the original payment method. Processing time is 5-7 business days for credit card refunds and 10-14 business days for bank transfers.`
	const baggage = `## 3. Baggage Handling

When a customer reports missing baggage, create a Property Irregularity Report immediately. Record the flight details, baggage tag numbers, and a description of each missing bag.`

	chunker := &MarkdownChunker{ChunkSize: 256, TokenCount: wordCount}
	assert.Equal(t, []Chunk{
		{
			Text:          "# Airline Customer Service Standard Operating Procedures",
			Metadata:      nil,
			SnippetOffset: intPtr(0),
		},
		{
			Text:          "h1: Airline Customer Service Standard Operating Procedures\n" + rebooking,
			Snippet:       rebooking,
			SnippetOffset: intPtr(strings.Index(airlineSOP, rebooking)),
			Metadata: map[string]string{
				"h1": "Airline Customer Service Standard Operating Procedures",
			},
		},
		{
			Text:          "h1: Airline Customer Service Standard Operating Procedures\n" + refunds,
			Snippet:       refunds,
			SnippetOffset: intPtr(strings.Index(airlineSOP, refunds)),
			Metadata: map[string]string{
				"h1": "Airline Customer Service Standard Operating Procedures",
			},
		},
		{
			Text:          "h1: Airline Customer Service Standard Operating Procedures\n" + baggage,
			Snippet:       baggage,
			SnippetOffset: intPtr(strings.Index(airlineSOP, baggage)),
			Metadata: map[string]string{
				"h1": "Airline Customer Service Standard Operating Procedures",
			},
		},
	}, chunker.Chunk(airlineSOP))
}

// ============================================================================
// Realistic ecommerce policy
// ============================================================================

var ecommercePolicy = `# E-Commerce Returns and Refund Policy

## Eligibility for Returns

Products may be returned within 30 days of delivery for a full refund, provided they are in their original condition with all tags attached and original packaging intact. Electronics and appliances must include all accessories, manuals, and cables that were included in the original shipment.

The following items are not eligible for return: personalized or custom-made products, intimate apparel and swimwear for hygiene reasons, perishable goods including food and flowers, downloadable software and digital content once accessed, and gift cards or store credit vouchers.

## Refund Processing

Refunds are processed to the original payment method within 5-7 business days after we receive and inspect the returned item. Credit card refunds may take an additional 3-5 business days to appear on the customer's statement depending on their bank's processing time.

## Dispute Resolution

If a customer disputes a charge related to an order, the billing team investigates within 48 hours. For double charges, the duplicate payment is refunded immediately without requiring a return.`

func TestMarkdownChunker_EcommercePolicy_384Tokens(t *testing.T) {
	const eligibility = `## Eligibility for Returns

Products may be returned within 30 days of delivery for a full refund, provided they are in their original condition with all tags attached and original packaging intact. Electronics and appliances must include all accessories, manuals, and cables that were included in the original shipment.

The following items are not eligible for return: personalized or custom-made products, intimate apparel and swimwear for hygiene reasons, perishable goods including food and flowers, downloadable software and digital content once accessed, and gift cards or store credit vouchers.`
	const refunds = `## Refund Processing

Refunds are processed to the original payment method within 5-7 business days after we receive and inspect the returned item. Credit card refunds may take an additional 3-5 business days to appear on the customer's statement depending on their bank's processing time.`
	const disputes = `## Dispute Resolution

If a customer disputes a charge related to an order, the billing team investigates within 48 hours. For double charges, the duplicate payment is refunded immediately without requiring a return.`

	chunker := &MarkdownChunker{ChunkSize: 384, TokenCount: wordCount}
	assert.Equal(t, []Chunk{
		{
			Text:          "# E-Commerce Returns and Refund Policy",
			Metadata:      nil,
			SnippetOffset: intPtr(0),
		},
		{
			Text:          "h1: E-Commerce Returns and Refund Policy\n" + eligibility,
			Snippet:       eligibility,
			SnippetOffset: intPtr(strings.Index(ecommercePolicy, eligibility)),
			Metadata:      map[string]string{"h1": "E-Commerce Returns and Refund Policy"},
		},
		{
			Text:          "h1: E-Commerce Returns and Refund Policy\n" + refunds,
			Snippet:       refunds,
			SnippetOffset: intPtr(strings.Index(ecommercePolicy, refunds)),
			Metadata:      map[string]string{"h1": "E-Commerce Returns and Refund Policy"},
		},
		{
			Text:          "h1: E-Commerce Returns and Refund Policy\n" + disputes,
			Snippet:       disputes,
			SnippetOffset: intPtr(strings.Index(ecommercePolicy, disputes)),
			Metadata:      map[string]string{"h1": "E-Commerce Returns and Refund Policy"},
		},
	}, chunker.Chunk(ecommercePolicy))
}

// ============================================================================
// Tool description — always single chunk
// ============================================================================

func TestMarkdownChunker_ToolDescription(t *testing.T) {
	toolText := `get_billing_ledger: Retrieve billing ledger entries
Domain: Billing
Categories: lookup, billing
Keywords: billing, payment, invoice
Example queries: check payment status; look up invoices`

	for _, size := range []int{200, 256, 384, 512} {
		chunker := &MarkdownChunker{ChunkSize: size, TokenCount: wordCount}
		assert.Equal(t, []Chunk{{
			Text:          toolText,
			SnippetOffset: intPtr(0),
		}}, chunker.Chunk(toolText),
			"tool description should be single chunk at size %d", size)
	}
}

// ============================================================================
// Indonesian content
// ============================================================================

func TestMarkdownChunker_Indonesian_256Tokens(t *testing.T) {
	indonesian := `# Kebijakan Pembatalan Reservasi Hotel

## Pembatalan Standar

Tamu dapat membatalkan reservasi hingga 24 jam sebelum tanggal check-in tanpa dikenakan biaya pembatalan.

## Pengembalian Dana

Pengembalian dana untuk pembatalan yang memenuhi syarat akan diproses dalam waktu 5-7 hari kerja.`

	const cancellation = `## Pembatalan Standar

Tamu dapat membatalkan reservasi hingga 24 jam sebelum tanggal check-in tanpa dikenakan biaya pembatalan.`
	const refunds = `## Pengembalian Dana

Pengembalian dana untuk pembatalan yang memenuhi syarat akan diproses dalam waktu 5-7 hari kerja.`

	chunker := &MarkdownChunker{ChunkSize: 256, TokenCount: wordCount}
	assert.Equal(t, []Chunk{
		{
			Text:          "# Kebijakan Pembatalan Reservasi Hotel",
			Metadata:      nil,
			SnippetOffset: intPtr(0),
		},
		{
			Text:          "h1: Kebijakan Pembatalan Reservasi Hotel\n" + cancellation,
			Snippet:       cancellation,
			SnippetOffset: intPtr(strings.Index(indonesian, cancellation)),
			Metadata:      map[string]string{"h1": "Kebijakan Pembatalan Reservasi Hotel"},
		},
		{
			Text:          "h1: Kebijakan Pembatalan Reservasi Hotel\n" + refunds,
			Snippet:       refunds,
			SnippetOffset: intPtr(strings.Index(indonesian, refunds)),
			Metadata:      map[string]string{"h1": "Kebijakan Pembatalan Reservasi Hotel"},
		},
	}, chunker.Chunk(indonesian))
}

// ============================================================================
// Markdown with code blocks
// ============================================================================

func TestMarkdownChunker_CodeBlocks(t *testing.T) {
	markdown := "# Setup\n\n## Install\n\nRun this command:\n\n" +
		"```bash\ngent setup onnx\n```\n\n" +
		"## Configure\n\nEdit your config file."

	const install = "## Install\n\nRun this command:\n\n```bash\ngent setup onnx\n```"
	const configure = "## Configure\n\nEdit your config file."
	chunker := &MarkdownChunker{ChunkSize: 256, TokenCount: wordCount}
	assert.Equal(t, []Chunk{
		{
			Text:          "# Setup",
			Metadata:      nil,
			SnippetOffset: intPtr(0),
		},
		{
			Text:          "h1: Setup\n" + install,
			Snippet:       install,
			SnippetOffset: intPtr(9),
			Metadata:      map[string]string{"h1": "Setup"},
		},
		{
			Text:          "h1: Setup\n" + configure,
			Snippet:       configure,
			SnippetOffset: intPtr(strings.Index(markdown, configure)),
			Metadata:      map[string]string{"h1": "Setup"},
		},
	}, chunker.Chunk(markdown))
}

func TestMarkdownChunker_SnippetOffsetEdgeCases(t *testing.T) {
	type input struct {
		text    string
		size    int
		overlap int
	}
	type expected struct {
		chunks []Chunk
	}
	type testRow struct {
		name     string
		input    input
		expected expected
	}

	repeatedDoc := `# Repeat

Same paragraph.

# Repeat

Same paragraph.`
	// Explicit quoted string required because Go raw string literals discard \r.
	crlfDoc := "# Title\r\n\r\nFirst line.\r\nSecond line."
	unicodeDoc := `# Kebijakan €100

Pembayaran café selesai.`
	preambleDoc := `   Leading preamble text.

# Heading

Body.`
	overlapDoc := `foo bar

new word`

	rows := []testRow{
		{
			name:  "repeated headings and paragraphs map to distinct offsets",
			input: input{text: repeatedDoc, size: 20},
			expected: expected{chunks: []Chunk{
				{
					Text: `# Repeat

Same paragraph.`,
					SnippetOffset: intPtr(0),
				},
				{
					Text: `# Repeat

Same paragraph.`,
					SnippetOffset: intPtr(27),
				},
			}},
		},
		{
			name:  "later chunks count CRLF bytes in their offsets",
			input: input{text: crlfDoc, size: 2},
			expected: expected{chunks: []Chunk{
				{
					Text:          "# Title",
					SnippetOffset: intPtr(0),
				},
				{
					Text:          "First line.",
					SnippetOffset: intPtr(11),
				},
				{
					Text:          "Second line.",
					SnippetOffset: intPtr(24),
				},
			}},
		},
		{
			name:  "later chunks count UTF-8 bytes instead of runes",
			input: input{text: unicodeDoc, size: 3},
			expected: expected{chunks: []Chunk{
				{
					Text:          "# Kebijakan €100",
					SnippetOffset: intPtr(0),
				},
				{
					Text: "Pembayaran café selesai.",
					// The source prefix has 20 UTF-8 bytes but only 18 runes.
					SnippetOffset: intPtr(20),
				},
			}},
		},
		{
			name: "leading Unicode whitespace keeps a UTF-8 byte offset",
			// The trimmed em space is one rune and occupies three UTF-8 bytes.
			input: input{text: "\u2003Refunds are available within 30 days.", size: 20},
			expected: expected{chunks: []Chunk{{
				Text:          "Refunds are available within 30 days.",
				SnippetOffset: intPtr(3),
			}}},
		},
		{
			name:  "trimmed preamble starts at first non-whitespace byte",
			input: input{text: preambleDoc, size: 20},
			expected: expected{chunks: []Chunk{
				{
					Text:          "Leading preamble text.",
					SnippetOffset: intPtr(3),
				},
				{
					Text: `# Heading

Body.`,
					SnippetOffset: intPtr(27),
				},
			}},
		},
		{
			name:  "embedding overlap preserves the second source location",
			input: input{text: overlapDoc, size: 2, overlap: 1},
			expected: expected{chunks: []Chunk{
				{
					Text:          "foo bar",
					SnippetOffset: intPtr(0),
				},
				{
					Text:          "bar new word",
					Snippet:       "new word",
					SnippetOffset: intPtr(9),
				},
			}},
		},
	}

	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			chunker := &MarkdownChunker{
				ChunkSize:    tc.input.size,
				ChunkOverlap: tc.input.overlap,
				TokenCount:   wordCount,
			}
			assert.Equal(t, tc.expected.chunks, chunker.Chunk(tc.input.text))
		})
	}
}
