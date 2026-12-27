package airline

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/policy"
	"github.com/rickchristie/gent/schema"
	"github.com/rickchristie/gent/search"
)

// -----------------------------------------------------------------------------
// Data Types
// -----------------------------------------------------------------------------

type Customer struct {
	ID            string   `json:"id"`
	Name          string   `json:"name"`
	Email         string   `json:"email"`
	Phone         string   `json:"phone"`
	FrequentFlyer string   `json:"frequent_flyer_tier"` // bronze, silver, gold, platinum
	BookingIDs    []string `json:"booking_ids"`
}

type Flight struct {
	FlightNumber    string    `json:"flight_number"`
	Origin          string    `json:"origin"`
	Destination     string    `json:"destination"`
	DepartureTime   time.Time `json:"departure_time"`
	ArrivalTime     time.Time `json:"arrival_time"`
	Aircraft        string    `json:"aircraft"`
	Status          string    `json:"status"` // scheduled, boarding, departed, arrived, cancelled, delayed
	AvailableSeats  int       `json:"available_seats"`
	EconomyPrice    float64   `json:"economy_price"`
	BusinessPrice   float64   `json:"business_price"`
	FirstClassPrice float64   `json:"first_class_price"`
}

type Booking struct {
	BookingID      string    `json:"booking_id"`
	CustomerID     string    `json:"customer_id"`
	FlightNumber   string    `json:"flight_number"`
	SeatNumber     string    `json:"seat_number"`
	Class          string    `json:"class"`  // economy, business, first
	Status         string    `json:"status"` // confirmed, cancelled, checked_in
	BookingDate    time.Time `json:"booking_date"`
	TotalPrice     float64   `json:"total_price"`
	MealPreference string    `json:"meal_preference"`
}

type Seat struct {
	SeatNumber  string `json:"seat_number"`
	Class       string `json:"class"`
	IsAvailable bool   `json:"is_available"`
	IsWindow    bool   `json:"is_window"`
	IsAisle     bool   `json:"is_aisle"`
	HasExtraLeg bool   `json:"has_extra_legroom"`
}

// -----------------------------------------------------------------------------
// Tool Input Types
// -----------------------------------------------------------------------------

type GetCustomerInfoInput struct {
	CustomerID string `json:"customer_id"`
	Email      string `json:"email"`
}

type GetBookingInfoInput struct {
	BookingID string `json:"booking_id"`
}

type GetFlightInfoInput struct {
	FlightNumber string `json:"flight_number"`
}

type GetFlightSeatsInfoInput struct {
	FlightNumber  string `json:"flight_number"`
	Class         string `json:"class"`
	AvailableOnly bool   `json:"available_only"`
}

type SearchFlightScheduleInput struct {
	Origin      string `json:"origin"`
	Destination string `json:"destination"`
	Date        string `json:"date"`
}

type RescheduleBookingInput struct {
	BookingID       string `json:"booking_id"`
	NewFlightNumber string `json:"new_flight_number"`
	NewSeatNumber   string `json:"new_seat_number"`
}

type CancelBookingInput struct {
	BookingID string `json:"booking_id"`
	Reason    string `json:"reason"`
}

type SendNotificationInput struct {
	CustomerID string `json:"customer_id"`
	Method     string `json:"method"`
	Subject    string `json:"subject"`
	Message    string `json:"message"`
}

// -----------------------------------------------------------------------------
// Tool Result Types
// -----------------------------------------------------------------------------

// RescheduleBookingResult is the result of rescheduling a booking.
type RescheduleBookingResult struct {
	Success        bool    `json:"success"`
	OldFlightNum   string  `json:"old_flight_number"`
	NewFlightNum   string  `json:"new_flight_number"`
	NewSeatNumber  string  `json:"new_seat_number"`
	ChangeFee      float64 `json:"change_fee"`
	FareDifference float64 `json:"fare_difference"`
	FareCredit     float64 `json:"fare_credit"`
	TotalCharge    float64 `json:"total_charge"`
	Message        string  `json:"message"`
}

// CancelBookingResult is the result of cancelling a booking.
type CancelBookingResult struct {
	Success      bool    `json:"success"`
	BookingID    string  `json:"booking_id"`
	RefundAmount float64 `json:"refund_amount"`
	RefundType   string  `json:"refund_type"` // cash, credit
	Message      string  `json:"message"`
}

// SendNotificationResult is the result of sending a notification.
type SendNotificationResult struct {
	Success bool   `json:"success"`
	Method  string `json:"method"`
	Message string `json:"message"`
}

// -----------------------------------------------------------------------------
// AirlineFixture
// -----------------------------------------------------------------------------

// AirlineFixture provides a complete airline mock environment with dynamic dates.
// All dates in the mock data are calculated relative to "today" from the TimeProvider,
// ensuring consistent behavior in LLM integration tests regardless of when they run.
type AirlineFixture struct {
	timeProvider gent.TimeProvider
	policySearch *policy.PolicySearchTool
	policyGet    *policy.GetPolicyTool

	// Instance data - not shared across fixtures
	customers map[string]*Customer
	flights   map[string]*Flight
	bookings  map[string]*Booking
	seats     map[string][]Seat
}

// NewAirlineFixture creates a new AirlineFixture with dynamic dates.
// If tp is nil, uses gent.DefaultTimeProvider. The embedder is required for
// PolicySearchTool (hybrid BM25+semantic policy search).
func NewAirlineFixture(
	tp gent.TimeProvider, embedder search.Embedder,
) *AirlineFixture {
	if tp == nil {
		tp = gent.NewDefaultTimeProvider()
	}

	f := &AirlineFixture{
		timeProvider: tp,
		customers:    make(map[string]*Customer),
		flights:      make(map[string]*Flight),
		bookings:     make(map[string]*Booking),
		seats:        make(map[string][]Seat),
	}

	f.initializeData()

	policies := airlinePolicies()
	searchTool, err := policy.NewPolicySearchTool(
		context.Background(), embedder, policies,
	)
	if err != nil {
		panic("airline: failed to create PolicySearchTool: " +
			err.Error())
	}
	f.policySearch = searchTool.
		WithName("search_policy").
		WithDescription(
			"Search policy by describing what you need " +
				"(e.g., 'change fee for economy', " +
				"'baggage allowance')").
		WithResultMode(policy.SearchResultTitle)
	f.policyGet = policy.NewGetPolicyTool(policies).
		WithName("get_policy").
		WithDescription("Get full policy content by ID")
	return f
}

// PolicySuggestionPrompt searches policies relevant to the conversation
// text and returns a formatted prompt section. Returns empty string if
// no policies match.
func (f *AirlineFixture) PolicySuggestionPrompt(
	ctx context.Context, text string,
) string {
	suggestions, err := f.policySearch.SuggestPolicies(
		ctx, text, 3,
	)
	if err != nil {
		log.Printf("Airline policy suggestions failed: %v", err)
		return ""
	}
	if len(suggestions) == 0 {
		return ""
	}
	var sb strings.Builder
	sb.WriteString("Policies that might be relevant:\n")
	for _, s := range suggestions {
		fmt.Fprintf(&sb, "- id: %s - %s\n", s.Id, s.Description)
	}
	sb.WriteString(
		"Use get_policy tool for relevant policies. " +
			"Use search_policy tool to find relevant " +
			"policy if suggested policies are not relevant.")
	return sb.String()
}

// TimeProvider returns the fixture's time provider.
func (f *AirlineFixture) TimeProvider() gent.TimeProvider {
	return f.timeProvider
}

// Today returns the fixture's current date for reference.
func (f *AirlineFixture) Today() time.Time {
	return f.timeProvider.Now()
}

// initializeData populates all mock data with dynamic dates.
func (f *AirlineFixture) initializeData() {
	now := f.timeProvider.Now()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)

	// Tomorrow's flights
	tomorrow := today.AddDate(0, 0, 1)
	// Day after tomorrow's flights
	dayAfterTomorrow := today.AddDate(0, 0, 2)

	// Booking dates (in the past)
	fiveDaysAgo := today.AddDate(0, 0, -5)
	threeDaysAgo := today.AddDate(0, 0, -3)
	sevenDaysAgo := today.AddDate(0, 0, -7)

	// Initialize customers
	f.customers = map[string]*Customer{
		"C001": {
			ID:            "C001",
			Name:          "John Smith",
			Email:         "john.smith@email.com",
			Phone:         "+1-555-0123",
			FrequentFlyer: "gold",
			BookingIDs:    []string{"BK001", "BK002"},
		},
		"C002": {
			ID:            "C002",
			Name:          "Sarah Johnson",
			Email:         "sarah.j@email.com",
			Phone:         "+1-555-0456",
			FrequentFlyer: "platinum",
			BookingIDs:    []string{"BK003"},
		},
	}

	// Initialize flights with dynamic dates
	// Tomorrow's flights: AA100 (morning), AA101 (afternoon), AA102 (evening)
	f.flights = map[string]*Flight{
		"AA100": {
			FlightNumber:    "AA100",
			Origin:          "JFK",
			Destination:     "LAX",
			DepartureTime:   tomorrow.Add(8 * time.Hour), // 8:00 AM
			ArrivalTime:     tomorrow.Add(11*time.Hour + 30*time.Minute),
			Aircraft:        "Boeing 777",
			Status:          "scheduled",
			AvailableSeats:  45,
			EconomyPrice:    299.00,
			BusinessPrice:   899.00,
			FirstClassPrice: 1599.00,
		},
		"AA101": {
			FlightNumber:    "AA101",
			Origin:          "JFK",
			Destination:     "LAX",
			DepartureTime:   tomorrow.Add(14 * time.Hour), // 2:00 PM
			ArrivalTime:     tomorrow.Add(17*time.Hour + 30*time.Minute),
			Aircraft:        "Airbus A320",
			Status:          "scheduled",
			AvailableSeats:  23,
			EconomyPrice:    329.00,
			BusinessPrice:   949.00,
			FirstClassPrice: 1699.00,
		},
		"AA102": {
			FlightNumber:    "AA102",
			Origin:          "JFK",
			Destination:     "LAX",
			DepartureTime:   tomorrow.Add(20 * time.Hour), // 8:00 PM
			ArrivalTime:     tomorrow.Add(23*time.Hour + 30*time.Minute),
			Aircraft:        "Boeing 787",
			Status:          "scheduled",
			AvailableSeats:  67,
			EconomyPrice:    279.00,
			BusinessPrice:   849.00,
			FirstClassPrice: 1499.00,
		},
		"AA200": {
			FlightNumber:    "AA200",
			Origin:          "JFK",
			Destination:     "LAX",
			DepartureTime:   dayAfterTomorrow.Add(9 * time.Hour), // 9:00 AM
			ArrivalTime:     dayAfterTomorrow.Add(12*time.Hour + 30*time.Minute),
			Aircraft:        "Boeing 777",
			Status:          "scheduled",
			AvailableSeats:  89,
			EconomyPrice:    269.00,
			BusinessPrice:   799.00,
			FirstClassPrice: 1399.00,
		},
	}

	// Initialize bookings with dynamic dates
	f.bookings = map[string]*Booking{
		"BK001": {
			BookingID:      "BK001",
			CustomerID:     "C001",
			FlightNumber:   "AA100",
			SeatNumber:     "12A",
			Class:          "economy",
			Status:         "confirmed",
			BookingDate:    fiveDaysAgo,
			TotalPrice:     299.00,
			MealPreference: "vegetarian",
		},
		"BK002": {
			BookingID:      "BK002",
			CustomerID:     "C001",
			FlightNumber:   "AA200",
			SeatNumber:     "3C",
			Class:          "business",
			Status:         "confirmed",
			BookingDate:    threeDaysAgo,
			TotalPrice:     799.00,
			MealPreference: "regular",
		},
		"BK003": {
			BookingID:      "BK003",
			CustomerID:     "C002",
			FlightNumber:   "AA101",
			SeatNumber:     "1A",
			Class:          "first",
			Status:         "confirmed",
			BookingDate:    sevenDaysAgo,
			TotalPrice:     1699.00,
			MealPreference: "kosher",
		},
	}

	// Initialize seats (static, not date-dependent)
	f.seats = map[string][]Seat{
		"AA100": {
			{SeatNumber: "1A", Class: "first", IsAvailable: false, IsWindow: true, IsAisle: false,
				HasExtraLeg: true},
			{SeatNumber: "1B", Class: "first", IsAvailable: true, IsWindow: false, IsAisle: true,
				HasExtraLeg: true},
			{SeatNumber: "2A", Class: "first", IsAvailable: true, IsWindow: true, IsAisle: false,
				HasExtraLeg: true},
			{SeatNumber: "3A", Class: "business", IsAvailable: true, IsWindow: true, IsAisle: false,
				HasExtraLeg: true},
			{SeatNumber: "3C", Class: "business", IsAvailable: false, IsWindow: false, IsAisle: true,
				HasExtraLeg: true},
			{SeatNumber: "10A", Class: "economy", IsAvailable: true, IsWindow: true, IsAisle: false,
				HasExtraLeg: false},
			{SeatNumber: "10B", Class: "economy", IsAvailable: true, IsWindow: false, IsAisle: false,
				HasExtraLeg: false},
			{SeatNumber: "10C", Class: "economy", IsAvailable: false, IsWindow: false, IsAisle: true,
				HasExtraLeg: false},
			{SeatNumber: "12A", Class: "economy", IsAvailable: false, IsWindow: true, IsAisle: false,
				HasExtraLeg: false},
			{SeatNumber: "15A", Class: "economy", IsAvailable: true, IsWindow: true, IsAisle: false,
				HasExtraLeg: true},
			{SeatNumber: "15C", Class: "economy", IsAvailable: true, IsWindow: false, IsAisle: true,
				HasExtraLeg: true},
		},
		"AA101": {
			{SeatNumber: "1A", Class: "first", IsAvailable: false, IsWindow: true, IsAisle: false,
				HasExtraLeg: true},
			{SeatNumber: "1B", Class: "first", IsAvailable: true, IsWindow: false, IsAisle: true,
				HasExtraLeg: true},
			{SeatNumber: "5A", Class: "business", IsAvailable: true, IsWindow: true, IsAisle: false,
				HasExtraLeg: true},
			{SeatNumber: "5C", Class: "business", IsAvailable: true, IsWindow: false, IsAisle: true,
				HasExtraLeg: true},
			{SeatNumber: "20A", Class: "economy", IsAvailable: true, IsWindow: true, IsAisle: false,
				HasExtraLeg: false},
		},
		"AA102": {
			// First class
			{SeatNumber: "1A", Class: "first", IsAvailable: true, IsWindow: true,
				IsAisle: false, HasExtraLeg: true},
			{SeatNumber: "1C", Class: "first", IsAvailable: false, IsWindow: false,
				IsAisle: true, HasExtraLeg: true},
			// Business
			{SeatNumber: "4A", Class: "business", IsAvailable: true, IsWindow: true,
				IsAisle: false, HasExtraLeg: true},
			{SeatNumber: "4C", Class: "business", IsAvailable: true, IsWindow: false,
				IsAisle: true, HasExtraLeg: true},
			{SeatNumber: "5A", Class: "business", IsAvailable: false, IsWindow: true,
				IsAisle: false, HasExtraLeg: true},
			// Economy exit row
			{SeatNumber: "14A", Class: "economy", IsAvailable: false, IsWindow: true,
				IsAisle: false, HasExtraLeg: true},
			{SeatNumber: "14B", Class: "economy", IsAvailable: true, IsWindow: false,
				IsAisle: false, HasExtraLeg: true},
			{SeatNumber: "14C", Class: "economy", IsAvailable: true, IsWindow: false,
				IsAisle: true, HasExtraLeg: true},
			{SeatNumber: "15A", Class: "economy", IsAvailable: true, IsWindow: true,
				IsAisle: false, HasExtraLeg: true},
			// Economy regular
			{SeatNumber: "22A", Class: "economy", IsAvailable: true, IsWindow: true,
				IsAisle: false, HasExtraLeg: false},
			{SeatNumber: "22B", Class: "economy", IsAvailable: true, IsWindow: false,
				IsAisle: false, HasExtraLeg: false},
			{SeatNumber: "22C", Class: "economy", IsAvailable: true, IsWindow: false,
				IsAisle: true, HasExtraLeg: false},
			{SeatNumber: "30A", Class: "economy", IsAvailable: false, IsWindow: true,
				IsAisle: false, HasExtraLeg: false},
			{SeatNumber: "30C", Class: "economy", IsAvailable: true, IsWindow: false,
				IsAisle: true, HasExtraLeg: false},
		},
	}

}

// -----------------------------------------------------------------------------
// Tool Methods
// -----------------------------------------------------------------------------

// GetCustomerInfoTool returns a tool that retrieves customer information.
func (f *AirlineFixture) GetCustomerInfoTool() gent.Tool[GetCustomerInfoInput] {
	return gent.DefineTool("get_customer_info",
		func(
			ctx context.Context, _ gent.LoopData, input GetCustomerInfoInput,
		) (*gent.ToolExecutionResponse, error) {
			if input.CustomerID != "" {
				if customer, exists := f.customers[input.CustomerID]; exists {
					return capturedToolResponse(customer, nil)
				}
				return capturedToolResponse(nil, fmt.Errorf("customer not found with ID: %s", input.CustomerID))
			}
			if input.Email != "" {
				for _, customer := range f.customers {
					if customer.Email == input.Email {
						return capturedToolResponse(customer, nil)
					}
				}
				return capturedToolResponse(nil, fmt.Errorf("customer not found with email: %s", input.Email))
			}
			return capturedToolResponse(nil, fmt.Errorf("must provide either customer_id or email"))
		}).Description("Retrieve customer information by customer ID or email address").
		ParameterSchema(schema.Object(map[string]*schema.Property{
			"customer_id": schema.String("The customer's unique ID (e.g., C001)"),
			"email":       schema.String("The customer's email address"),
		})).Domain("Customer").Categories("lookup", "customer").Keywords(
		"customer", "passenger", "profile",
		"email", "frequent flyer",
	).SyntheticQueries(
		"find customer by email",
		"look up passenger information",
		"get customer profile",
	).MustBuild()
}

// GetBookingInfoTool returns a tool that retrieves booking details.
func (f *AirlineFixture) GetBookingInfoTool() gent.Tool[GetBookingInfoInput] {
	return gent.DefineTool("get_booking_info",
		func(
			ctx context.Context, _ gent.LoopData, input GetBookingInfoInput,
		) (*gent.ToolExecutionResponse, error) {
			if input.BookingID == "" {
				return capturedToolResponse(nil, fmt.Errorf("booking_id is required"))
			}
			if booking, exists := f.bookings[input.BookingID]; exists {
				return capturedToolResponse(booking, nil)
			}
			return capturedToolResponse(nil, fmt.Errorf("booking not found: %s", input.BookingID))
		}).Description("Retrieve booking details by booking ID").
		ParameterSchema(schema.Object(map[string]*schema.Property{
			"booking_id": schema.String("The booking reference ID (e.g., BK001)"),
		}, "booking_id")).Domain("Booking").Categories("lookup", "booking").Keywords(
		"booking", "reservation", "itinerary",
		"confirmation",
	).SyntheticQueries(
		"find booking details",
		"look up reservation by ID",
		"check booking status",
	).MustBuild()
}

// GetFlightInfoTool returns a tool that retrieves flight information.
func (f *AirlineFixture) GetFlightInfoTool() gent.Tool[GetFlightInfoInput] {
	return gent.DefineTool("get_flight_info",
		func(
			ctx context.Context, _ gent.LoopData, input GetFlightInfoInput,
		) (*gent.ToolExecutionResponse, error) {
			if input.FlightNumber == "" {
				return capturedToolResponse(nil, fmt.Errorf("flight_number is required"))
			}
			if flight, exists := f.flights[input.FlightNumber]; exists {
				return capturedToolResponse(flight, nil)
			}
			return capturedToolResponse(nil, fmt.Errorf("flight not found: %s", input.FlightNumber))
		}).Description("Retrieve flight information by flight number").
		ParameterSchema(schema.Object(map[string]*schema.Property{
			"flight_number": schema.String("The flight number (e.g., AA100)"),
		}, "flight_number")).Domain("Flight").Categories("lookup", "flight").
		Keywords(
			"flight", "departure", "arrival",
			"status", "aircraft",
		).SyntheticQueries(
		"check flight status",
		"get flight departure time",
		"look up flight information",
	).MustBuild()
}

// GetFlightSeatsInfoTool returns a tool that retrieves seat availability for a flight.
func (f *AirlineFixture) GetFlightSeatsInfoTool() gent.Tool[GetFlightSeatsInfoInput] {
	return gent.DefineTool("get_flight_seats_info",
		func(
			ctx context.Context, _ gent.LoopData, input GetFlightSeatsInfoInput,
		) (*gent.ToolExecutionResponse, error) {
			if input.FlightNumber == "" {
				return capturedToolResponse(nil, fmt.Errorf("flight_number is required"))
			}
			seats, exists := f.seats[input.FlightNumber]
			if !exists {
				return capturedToolResponse(nil, fmt.Errorf("no seat data for flight: %s", input.FlightNumber))
			}

			var filtered []Seat
			for _, seat := range seats {
				if input.Class != "" && seat.Class != input.Class {
					continue
				}
				if input.AvailableOnly && !seat.IsAvailable {
					continue
				}
				filtered = append(filtered, seat)
			}
			return capturedToolResponse(filtered, nil)
		}).Description("Retrieve seat availability and details for a specific flight").
		ParameterSchema(schema.Object(map[string]*schema.Property{
			"flight_number":  schema.String("The flight number (e.g., AA100)"),
			"class":          schema.String("Filter by class: economy, business, or first (optional)"),
			"available_only": schema.Boolean("If true, only return available seats"),
		}, "flight_number")).Domain("Flight").Categories("lookup", "seat").Keywords(
		"seat", "availability", "window",
		"aisle", "legroom", "class",
	).SyntheticQueries(
		"check available seats",
		"find window seat",
		"seat availability on flight",
	).MustBuild()
}

// SearchFlightScheduleTool returns a tool that searches for available flights.
func (f *AirlineFixture) SearchFlightScheduleTool() gent.Tool[SearchFlightScheduleInput] {
	return gent.DefineTool("search_flight_schedule",
		func(
			ctx context.Context, _ gent.LoopData, input SearchFlightScheduleInput,
		) (*gent.ToolExecutionResponse, error) {
			if input.Origin == "" || input.Destination == "" || input.Date == "" {
				return capturedToolResponse(nil, fmt.Errorf("origin, destination, and date are required"))
			}

			date, err := time.Parse("2006-01-02", input.Date)
			if err != nil {
				return capturedToolResponse(nil, fmt.Errorf("invalid date format, use YYYY-MM-DD: %v", err))
			}

			var results []*Flight
			for _, flight := range f.flights {
				if flight.Origin == input.Origin && flight.Destination == input.Destination {
					flightDate := flight.DepartureTime.Truncate(24 * time.Hour)
					searchDate := date.Truncate(24 * time.Hour)
					if flightDate.Equal(searchDate) && flight.AvailableSeats > 0 {
						results = append(results, flight)
					}
				}
			}
			if len(results) == 0 {
				return capturedToolResponse(nil, fmt.Errorf("no flights found from %s to %s on %s",
					input.Origin, input.Destination, input.Date))
			}
			return capturedToolResponse(results, nil)
		}).Description("Search for available flights between two airports on a specific date").
		ParameterSchema(schema.Object(map[string]*schema.Property{
			"origin":      schema.String("Origin airport code (e.g., JFK)"),
			"destination": schema.String("Destination airport code (e.g., LAX)"),
			"date":        schema.String("Travel date in YYYY-MM-DD format"),
		}, "origin", "destination", "date")).Domain("Flight").
		Categories("search", "schedule").Keywords(
		"schedule", "availability", "route",
		"date", "origin", "destination",
	).SyntheticQueries(
		"search for flights between airports",
		"find available flights on date",
		"flight schedule search",
	).MustBuild()
}

// RescheduleBookingTool returns a tool that reschedules a booking to a new flight.
func (f *AirlineFixture) RescheduleBookingTool() gent.Tool[RescheduleBookingInput] {
	return gent.DefineTool("reschedule_booking",
		func(
			ctx context.Context, _ gent.LoopData, input RescheduleBookingInput,
		) (*gent.ToolExecutionResponse, error) {
			booking, exists := f.bookings[input.BookingID]
			if !exists {
				return capturedToolResponse(nil, fmt.Errorf("booking not found: %s", input.BookingID))
			}

			newFlight, exists := f.flights[input.NewFlightNumber]
			if !exists {
				return capturedToolResponse(nil, fmt.Errorf("flight not found: %s", input.NewFlightNumber))
			}

			if newFlight.AvailableSeats <= 0 {
				return capturedToolResponse(nil, fmt.Errorf(
					"no available seats on flight %s", input.NewFlightNumber))
			}

			// Calculate fees based on class and frequent flyer status
			customer := f.customers[booking.CustomerID]
			changeFee := 50.0
			if booking.Class == "business" {
				changeFee = 0
			} else if booking.Class == "first" {
				changeFee = 0
			}
			if customer != nil && (customer.FrequentFlyer == "gold" ||
				customer.FrequentFlyer == "platinum") {
				changeFee = 0
			}

			// Calculate fare difference
			var oldPrice, newPrice float64
			oldFlight := f.flights[booking.FlightNumber]
			switch booking.Class {
			case "economy":
				oldPrice = oldFlight.EconomyPrice
				newPrice = newFlight.EconomyPrice
			case "business":
				oldPrice = oldFlight.BusinessPrice
				newPrice = newFlight.BusinessPrice
			case "first":
				oldPrice = oldFlight.FirstClassPrice
				newPrice = newFlight.FirstClassPrice
			}

			fareDiff := newPrice - oldPrice
			var fareCredit float64
			if fareDiff < 0 {
				fareCredit = -fareDiff
				fareDiff = 0
			}

			// Assign seat if not specified
			newSeat := input.NewSeatNumber
			if newSeat == "" {
				newSeat = "TBD (assigned at check-in)"
			}

			// Update mock data
			oldFlightNum := booking.FlightNumber
			booking.FlightNumber = input.NewFlightNumber
			booking.SeatNumber = newSeat
			booking.TotalPrice = newPrice

			msg := fmt.Sprintf(
				"Successfully rescheduled from %s to %s. "+
					"Total charge: $%.2f.",
				oldFlightNum, input.NewFlightNumber,
				changeFee+fareDiff,
			)
			if fareCredit > 0 {
				msg += fmt.Sprintf(
					" A fare credit of $%.2f will be "+
						"applied to your account within "+
						"3-5 business days.",
					fareCredit,
				)
			}

			return capturedToolResponse(&RescheduleBookingResult{
				Success:        true,
				OldFlightNum:   oldFlightNum,
				NewFlightNum:   input.NewFlightNumber,
				NewSeatNumber:  newSeat,
				ChangeFee:      changeFee,
				FareDifference: fareDiff,
				FareCredit:     fareCredit,
				TotalCharge:    changeFee + fareDiff,
				Message:        msg,
			}, nil)
		}).Description("Reschedule an existing booking to a different flight").
		ParameterSchema(schema.Object(map[string]*schema.Property{
			"booking_id":        schema.String("The booking ID to reschedule"),
			"new_flight_number": schema.String("The new flight number to reschedule to"),
			"new_seat_number":   schema.String("The desired seat on the new flight (optional)"),
		}, "booking_id", "new_flight_number")).Domain("Booking").
		Categories("mutation", "reschedule").Keywords(
		"reschedule", "change", "modify",
		"move", "rebook",
	).SyntheticQueries(
		"reschedule my flight",
		"change booking to different flight",
		"move reservation to later time",
	).MustBuild()
}

// CancelBookingTool returns a tool that cancels a booking.
func (f *AirlineFixture) CancelBookingTool() gent.Tool[CancelBookingInput] {
	return gent.DefineTool("cancel_booking",
		func(
			ctx context.Context, _ gent.LoopData, input CancelBookingInput,
		) (*gent.ToolExecutionResponse, error) {
			booking, exists := f.bookings[input.BookingID]
			if !exists {
				return capturedToolResponse(nil, fmt.Errorf("booking not found: %s", input.BookingID))
			}

			if booking.Status == "cancelled" {
				return capturedToolResponse(nil, fmt.Errorf("booking %s is already cancelled", input.BookingID))
			}

			// Calculate refund (simplified)
			refundAmount := booking.TotalPrice - 100.0 // $100 cancellation fee
			if refundAmount < 0 {
				refundAmount = 0
			}

			booking.Status = "cancelled"

			return capturedToolResponse(&CancelBookingResult{
				Success:      true,
				BookingID:    input.BookingID,
				RefundAmount: refundAmount,
				RefundType:   "credit",
				Message: fmt.Sprintf("Booking %s cancelled. Travel credit of $%.2f issued.",
					input.BookingID, refundAmount),
			}, nil)
		}).Description("Cancel an existing booking and process refund").
		ParameterSchema(schema.Object(map[string]*schema.Property{
			"booking_id": schema.String("The booking ID to cancel"),
			"reason":     schema.String("Reason for cancellation"),
		}, "booking_id")).Domain("Booking").Categories("mutation", "cancel").
		Keywords(
			"cancel", "refund", "void",
		).SyntheticQueries(
		"cancel my booking",
		"request booking cancellation",
		"cancel flight reservation",
	).MustBuild()
}

// SendNotificationTool returns a tool that sends notifications to customers.
func (f *AirlineFixture) SendNotificationTool() gent.Tool[SendNotificationInput] {
	return gent.DefineTool("send_notification",
		func(
			ctx context.Context, _ gent.LoopData, input SendNotificationInput,
		) (*gent.ToolExecutionResponse, error) {
			customer, exists := f.customers[input.CustomerID]
			if !exists {
				return capturedToolResponse(nil, fmt.Errorf("customer not found: %s", input.CustomerID))
			}

			if input.Method != "email" && input.Method != "sms" {
				return capturedToolResponse(nil, fmt.Errorf(
					"invalid method: %s (must be email or sms)", input.Method))
			}

			destination := customer.Email
			if input.Method == "sms" {
				destination = customer.Phone
			}

			return capturedToolResponse(&SendNotificationResult{
				Success: true,
				Method:  input.Method,
				Message: fmt.Sprintf("Notification sent via %s to %s: %s",
					input.Method, destination, input.Message),
			}, nil)
		}).Description("Send email or SMS notification to customer about booking changes").
		ParameterSchema(schema.Object(map[string]*schema.Property{
			"customer_id": schema.String("Customer ID to notify"),
			"method":      schema.String("Notification method: email or sms").Enum("email", "sms"),
			"subject":     schema.String("Subject of the notification"),
			"message":     schema.String("The notification message content"),
		}, "customer_id", "method", "message")).Domain("Communication").
		Categories("notification", "communication").Keywords(
		"email", "sms", "notify", "message",
		"send", "alert",
	).SyntheticQueries(
		"send email to customer",
		"notify passenger about changes",
		"send booking confirmation",
	).MustBuild()
}

// RegisterAllTools registers all airline tools from this fixture to a toolchain.
func (f *AirlineFixture) RegisterAllTools(tc gent.ToolChain) {
	tc.RegisterTool(f.GetCustomerInfoTool())
	tc.RegisterTool(f.GetBookingInfoTool())
	tc.RegisterTool(f.GetFlightInfoTool())
	tc.RegisterTool(f.GetFlightSeatsInfoTool())
	tc.RegisterTool(f.policySearch)
	tc.RegisterTool(f.policyGet)
	tc.RegisterTool(f.SearchFlightScheduleTool())
	tc.RegisterTool(f.RescheduleBookingTool())
	tc.RegisterTool(f.CancelBookingTool())
	tc.RegisterTool(f.SendNotificationTool())
}

// RegisterAllToolsSearch registers all airline tools with
// IndexableTool metadata for use with SearchChain toolchain.
func (f *AirlineFixture) RegisterAllToolsSearch(
	tc gent.ToolChain,
) {
	tc.RegisterTool(f.GetCustomerInfoTool())
	tc.RegisterTool(f.GetBookingInfoTool())
	tc.RegisterTool(f.GetFlightInfoTool())
	tc.RegisterTool(f.GetFlightSeatsInfoTool())
	// PolicySearchTool implements IndexableTool — register directly.
	tc.RegisterTool(f.policySearch)
	tc.RegisterTool(f.policyGet)
	tc.RegisterTool(f.SearchFlightScheduleTool())
	tc.RegisterTool(f.RescheduleBookingTool())
	tc.RegisterTool(f.CancelBookingTool())
	tc.RegisterTool(f.SendNotificationTool())
}

// TomorrowDate returns tomorrow's date in YYYY-MM-DD format.
// Useful for tests that need to search for flights.
func (f *AirlineFixture) TomorrowDate() string {
	now := f.timeProvider.Now()
	tomorrow := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, 1)
	return tomorrow.Format("2006-01-02")
}

// DayAfterTomorrowDate returns the day after tomorrow's date in YYYY-MM-DD format.
func (f *AirlineFixture) DayAfterTomorrowDate() string {
	now := f.timeProvider.Now()
	dat := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, 2)
	return dat.Format("2006-01-02")
}
