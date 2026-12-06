// Command seed fills a LOCAL development database with realistic demo data
// that matches the production schema exactly (every migration applied).
//
// Usage:
//
//	go run ./cmd/seed -keeper <user-uuid>
//	go run ./cmd/seed -keeper <user-uuid> -city "New Delhi"
//	go run ./cmd/seed -keeper <user-uuid> -clean-all
//
// -keeper   your own user UUID; never modified, only linked to
// -city     must match one of the allCities names (default: New Delhi)
// -clean-all wipe ALL non-keeper data before inserting (full local reset)
//
// Schema notes (from migrations 0001→0056):
//   - users has NO password_hash (dropped in 0019 — OAuth only)
//   - plans needs review_status='approved' to appear in plans_discoverable view
//   - chat_rooms.plan_id is nullable (DMs have kind='dm', dm_key set)
//   - stories.audience is an ENUM ('connections'|'community')
//   - connections.status is connection_status ENUM
//   - post visibility check: ('private','public','connections','community')
//   - venues.active BOOLEAN (added 0055)
//   - communities.membership_type community_type ENUM
//   - user_preferences.intents text[]
//   - bookings.status booking_status ENUM
//
// Refuses to run when APP_ENV is set to anything except "dev".
package main

import (
	"context"
	"flag"
	"fmt"
	"math/rand"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hivemind/backend/config"
	"github.com/hivemind/backend/internal/users"
)

const seedDomain = "@seed.hivemind.local"

// ─── Reference data ──────────────────────────────────────────────────────────

type cityDef struct {
	name, state, tz string
	lat, lng        float64
}

// allCities — all eight cities seeded with proper Indian coordinates.
// Index 0 is the default keeper city (New Delhi).
var allCities = []cityDef{
	{name: "New Delhi", state: "Delhi", tz: "Asia/Kolkata", lat: 28.6139, lng: 77.2090},
	{name: "Bengaluru", state: "Karnataka", tz: "Asia/Kolkata", lat: 12.9716, lng: 77.5946},
	{name: "Mumbai", state: "Maharashtra", tz: "Asia/Kolkata", lat: 19.0760, lng: 72.8777},
	{name: "Hyderabad", state: "Telangana", tz: "Asia/Kolkata", lat: 17.3850, lng: 78.4867},
	{name: "Pune", state: "Maharashtra", tz: "Asia/Kolkata", lat: 18.5204, lng: 73.8567},
	{name: "Chennai", state: "Tamil Nadu", tz: "Asia/Kolkata", lat: 13.0827, lng: 80.2707},
	{name: "Kolkata", state: "West Bengal", tz: "Asia/Kolkata", lat: 22.5726, lng: 88.3639},
	{name: "Ahmedabad", state: "Gujarat", tz: "Asia/Kolkata", lat: 23.0225, lng: 72.5714},
}

// person — one seed user. cityIdx indexes allCities.
// born is the DOB year; the seeder picks a random month/day.
// Interests are auto-assigned (6–9 from the pool) so Meet deck eligibility
// (cardinality >= 5) is always satisfied.
type person struct {
	first, last string
	gender      string // "male" | "female"
	job, edu    string
	born        int // 1991–2002
	cityIdx     int // index into allCities
	bio         string
}

// 24 people, spread across all 8 cities with Delhi having the most density
// so the keeper's Meet deck is populated immediately.
var people = []person{
	// ── New Delhi (0) ──────────────────────────────────────────────────────
	{"Aarav", "Mehta", "male", "Product designer at a fintech", "NID Ahmedabad", 1997, 0,
		"Filter coffee first, Figma second. New to Delhi and keen on weekend treks and board-game nights."},
	{"Diya", "Nair", "female", "Data scientist", "IISc Bengaluru", 1998, 0,
		"I collect playlists and half-finished sketchbooks. Always up for a long brunch."},
	{"Manav", "Agarwal", "male", "Strategy consultant", "SRCC Delhi", 1995, 0,
		"Travel-obsessed, packing light. Ask me about my 12-hour train stories."},
	{"Priya", "Shetty", "female", "Marketing manager", "Manipal University", 1999, 0,
		"Coastal soul in a landlocked city. Beach trip planner in residence."},
	{"Dev", "Malhotra", "male", "Comedy writer & open-mic host", "Delhi University", 1993, 0,
		"Open-mic regular. I promise to be funnier in person than in this bio."},
	// ── Bengaluru (1) ──────────────────────────────────────────────────────
	{"Kabir", "Sharma", "male", "Startup founder (climate tech)", "IIT Bombay", 1994, 1,
		"Building something for the planet, running Cubbon Park loops before sunrise."},
	{"Ananya", "Iyer", "female", "UX researcher", "Christ University", 1999, 1,
		"Museum dates, street food, terrible puns. Ask me about my plant collection."},
	{"Rohan", "Kulkarni", "male", "Backend engineer", "PES University", 1996, 1,
		"Cricket on weekends, cooking experiments on weeknights. Will trade recipes for recommendations."},
	{"Meera", "Reddy", "female", "Doctor (resident)", "St. John's Medical College", 1997, 1,
		"Sleep-deprived but social. Weekend hikes are how I reset."},
	// ── Mumbai (2) ─────────────────────────────────────────────────────────
	{"Arjun", "Bhat", "male", "Photographer & creative director", "Self-taught", 1993, 2,
		"Film cameras, chai stalls and golden hour. Happy to shoot your next meetup."},
	{"Ishita", "Banerjee", "female", "Brand strategist", "Symbiosis Pune", 1998, 2,
		"Bookshop crawler. Currently reading too many things at once."},
	{"Neel", "Desai", "male", "Investment analyst", "IIM Bangalore", 1995, 2,
		"Numbers by day, football by night. Looking for a Sunday five-a-side crew."},
	// ── Hyderabad (3) ──────────────────────────────────────────────────────
	{"Vikram", "Singh", "male", "Musician & songwriter", "Berklee Online", 1992, 3,
		"Guitar, open mics and late-night jam sessions. Bring an instrument or just good vibes."},
	{"Sana", "Khan", "female", "Chef de partie", "Culinary Academy of India", 1996, 3,
		"Feeding people is my love language. Dinner clubs are my happy place."},
	{"Aditya", "Rao", "male", "Game developer", "IIIT Hyderabad", 2000, 3,
		"Indie games, board games, any games. I will teach you Catan gently."},
	// ── Pune (4) ───────────────────────────────────────────────────────────
	{"Tara", "Menon", "female", "Yoga teacher & wellness coach", "Kaivalyadhama", 1993, 4,
		"Sunrise flows and slow mornings. Let's walk and talk."},
	{"Siddharth", "Joshi", "male", "Filmmaker", "FTII Pune", 1991, 4,
		"Short films, long walks. Always casting for friends who like the outdoors."},
	// ── Chennai (5) ────────────────────────────────────────────────────────
	{"Kavya", "Pillai", "female", "Journalist", "ACJ Chennai", 1997, 5,
		"Curious about everyone's story. Best conversations happen over dosa."},
	{"Lakshmi", "Krishnan", "female", "Classical dancer", "Kalakshetra", 1994, 5,
		"Bharatanatyam and Bollywood in equal parts. Dance-floor friendly."},
	// ── Kolkata (6) ────────────────────────────────────────────────────────
	{"Rahul", "Verma", "male", "Architect", "CEPT Ahmedabad", 1991, 6,
		"Sketching buildings, chasing good light. Weekend cycling routes welcome."},
	{"Riya", "Sen", "female", "Biotech researcher", "NCBS Bengaluru", 1999, 6,
		"Lab coat off, hiking boots on. Wildlife photography is my side quest."},
	// ── Ahmedabad (7) ──────────────────────────────────────────────────────
	{"Harsh", "Patel", "male", "Cloud engineer", "NIT Surat", 1996, 7,
		"Trek, tech, tea. Currently planning Kudremukh."},
	{"Zoya", "Ali", "female", "Illustrator & art director", "Srishti Manipal", 2000, 7,
		"Doodles on napkins, gouache on weekends. Cafés with good light only."},
	// ── Extra Delhi — more Meet deck density ───────────────────────────────
	{"Nisha", "Kapoor", "female", "Fitness coach", "Miranda House Delhi", 1998, 0,
		"Run club regular. Coffee after every long run, non-negotiable."},
}

// Interest + hobby pools (must yield >= 5 per user for Meet deck eligibility).
var interestPool = []string{
	"Food", "Coffee", "Sports", "Fitness", "Travel", "Music", "Movies",
	"Gaming", "Books", "Technology", "Startups", "Art", "Photography",
	"Adventure", "Networking", "Dance", "Comedy", "Nature",
}
var hobbyPool = []string{
	"Cooking", "Trekking", "Board games", "Painting", "Running", "Cycling",
	"Guitar", "Journaling", "Baking", "Yoga", "Stand-up comedy", "Gardening",
	"Pottery", "Chess", "Badminton", "Dancing", "Photography", "Reading",
}

// Intent values must satisfy the user_preferences check: free-form text[].
var intentPool = []string{"friends", "activity_partners", "networking", "dating"}

// ─── Venues ──────────────────────────────────────────────────────────────────

type venueDef struct {
	name, addr string
	lat, lng   float64
}

// venuesByCityIdx maps cityIdx → venues (coordinates are real lat/lng).
var venuesByCityIdx = map[int][]venueDef{
	0: { // New Delhi
		{"Blue Tokai Coffee, Lado Sarai", "Lado Sarai, Mehrauli, New Delhi", 28.5245, 77.1855},
		{"The Piano Man Jazz Club", "B-6/28 Safdarjung Enclave, New Delhi", 28.5672, 77.2090},
		{"Lodhi Garden", "Lodhi Rd, Lodhi Estate, New Delhi", 28.5933, 77.2197},
		{"Hauz Khas Village", "Hauz Khas, South Delhi", 28.5494, 77.2001},
		{"India Habitat Centre", "Lodi Road, New Delhi", 28.5935, 77.2219},
		{"Sunder Nursery", "Hazrat Nizamuddin East, New Delhi", 28.5942, 77.2433},
		{"Social Hauz Khas", "9A & 12, Hauz Khas Village, New Delhi", 28.5491, 77.2004},
		{"Dilli Haat, INA", "Sri Aurobindo Marg, INA Colony, New Delhi", 28.5742, 77.2091},
	},
	1: { // Bengaluru
		{"Third Wave Coffee, Indiranagar", "100 Feet Rd, Indiranagar, Bengaluru", 12.9784, 77.6408},
		{"Toit Brewpub", "298 100 Feet Rd, Indiranagar, Bengaluru", 12.9791, 77.6407},
		{"Cubbon Park (Bandstand)", "Kasturba Rd, Ambedkar Veedhi, Bengaluru", 12.9763, 77.5929},
		{"Church Street Social", "46/1 Church St, Bengaluru", 12.9752, 77.6068},
		{"Cult.fit Koramangala", "80 Feet Rd, Koramangala, Bengaluru", 12.9352, 77.6245},
		{"Lalbagh Botanical Garden", "Mavalli, Lalbagh West Gate, Bengaluru", 12.9507, 77.5848},
		{"Ranga Shankara", "JP Nagar 2nd Phase, Bengaluru", 12.9107, 77.5850},
		{"Windmills Craftworks", "Whitefield Main Rd, Bengaluru", 12.9866, 77.7300},
	},
	2: { // Mumbai
		{"The Bombay Canteen", "Process House, Kamala Mills, Lower Parel, Mumbai", 19.0026, 72.8293},
		{"Bandra Fort (Castella de Aguada)", "Bandra West, Mumbai", 19.0574, 72.8193},
		{"Blue Frog", "Mathuradas Mill Compound, Lower Parel, Mumbai", 18.9993, 72.8281},
		{"Kala Ghoda Café", "10 Ropewalk Ln, Kala Ghoda, Mumbai", 18.9285, 72.8320},
		{"Marine Drive Promenade", "Netaji Subhash Chandra Bose Rd, Mumbai", 18.9438, 72.8231},
	},
	3: { // Hyderabad
		{"Lamakaan Cultural Space", "Road No. 1, Banjara Hills, Hyderabad", 17.4234, 78.4384},
		{"Durgam Cheruvu (Secret Lake)", "Madhapur, Hyderabad", 17.4400, 78.3848},
		{"Novotel Hyderabad Convention Centre", "Hitec City, Madhapur, Hyderabad", 17.4505, 78.3804},
		{"The Garage Café", "Road 78, Jubilee Hills, Hyderabad", 17.4326, 78.4073},
	},
	4: { // Pune
		{"Independence Brewing Company", "Kalyani Nagar, Pune", 18.5508, 73.9013},
		{"Shivaji Park", "Sadashiv Peth, Pune", 18.5163, 73.8567},
		{"Pagdandi Books Chai Café", "Baner Rd, Pune", 18.5597, 73.7880},
		{"The Flour Works", "Koregaon Park, Pune", 18.5396, 73.8938},
	},
	5: { // Chennai
		{"Amethyst Café", "Whites Rd, Royapettah, Chennai", 13.0567, 80.2612},
		{"Elliot's Beach (Bessie)", "Besant Nagar, Chennai", 13.0002, 80.2760},
		{"The Velveteen Rabbit", "3rd Ave, Anna Nagar, Chennai", 13.0846, 80.2101},
	},
	6: { // Kolkata
		{"Olypub", "Park St, Kolkata", 22.5503, 88.3524},
		{"Victoria Memorial Grounds", "Queens Way, Kolkata", 22.5448, 88.3426},
		{"Someplace Else (Park Hotel)", "17 Park St, Kolkata", 22.5503, 88.3524},
	},
	7: { // Ahmedabad
		{"Sabarmati Riverfront", "Riverfront West, Ellis Bridge, Ahmedabad", 23.0225, 72.5850},
		{"Amdavad ni Gufa", "University Area, Navrangpura, Ahmedabad", 23.0345, 72.5590},
	},
}

// ─── Plans ────────────────────────────────────────────────────────────────────

// planDef describes one plan.
// cat must be one of the category names seeded in migration 0038/0047:
//
//	Food Coffee Sports Fitness Travel Music Movies Gaming Books Technology
//	Startups Art Photography Adventure Networking Drinks Dinner Brunch Walk Party Workshop
//
// join must be "open" | "approval" | "invite_only" (plan_join_mode enum).
type planDef struct {
	title, desc, cat string
	hour, dur, cap   int
	priceINR         int64 // stored as paise (*100)
	join             string // "open" | "approval"
}

var plansByCityIdx = map[int][]planDef{
	0: { // New Delhi
		{"Lodhi Art District walk & chai",
			"A guided 2-hour walk through the open-air street-art colony, ending at Blue Tokai.",
			"Photography", 9, 2, 16, 0, "open"},
		{"Rooftop sundowner at Hauz Khas",
			"Cocktails, live acoustic music and a clear-sky sunset over the deer park.",
			"Drinks", 18, 3, 20, 599, "open"},
		{"Old Delhi heritage food walk",
			"Paranthe Wali Gali, Karim's and rabdi at Kuremal. Come very hungry.",
			"Food", 11, 3, 12, 799, "approval"},
		{"Stand-up open mic — Delhi edition",
			"Five-minute sets or just come to laugh. Supportive room, zero pressure.",
			"Party", 19, 3, 30, 299, "open"},
		{"Sunder Nursery sunrise yoga",
			"Free-flow yoga in one of Delhi's most beautiful Mughal gardens. Mats provided.",
			"Fitness", 6, 2, 20, 350, "open"},
		{"Startup founders' coffee circle (Delhi)",
			"Small-group conversation about building things. No pitches — just problems and ideas.",
			"Networking", 9, 2, 14, 0, "open"},
		{"Sunday cycle: Lodhi to Sunder Nursery",
			"A 15 km flat ride on Delhi's cycling track. Cycles on rent (₹200 extra). Breakfast after.",
			"Adventure", 7, 3, 18, 250, "open"},
		{"Dilli Haat craft & cuisine evening",
			"Explore handloom stalls together and share a regional thali. Great for newcomers.",
			"Food", 17, 2, 16, 0, "open"},
	},
	1: { // Bengaluru
		{"Cubbon Park sunrise walk",
			"A relaxed 5 km walk through the park followed by chai. No pace pressure.",
			"Walk", 6, 2, 20, 0, "open"},
		{"Sundowner & board games on a rooftop",
			"Craft beer, Catan and Codenames as the sun goes down. Beginners very welcome.",
			"Drinks", 18, 3, 12, 499, "open"},
		{"Long-table dinner: 8 strangers, one tasting menu",
			"A chef-led five-course dinner at one big table. Come hungry, leave with friends.",
			"Dinner", 20, 3, 8, 1499, "approval"},
		{"Run club: 8 km easy pace + chai",
			"All paces welcome — nobody gets left behind. Chai stop at the end.",
			"Fitness", 6, 2, 25, 0, "open"},
		{"Beginner film photography walk at Lalbagh",
			"Bring any camera (phone is fine). We'll walk Lalbagh and talk light and composition.",
			"Photography", 16, 3, 12, 599, "open"},
		{"Pottery workshop for beginners",
			"Hands-on wheel throwing. You take home what you make.",
			"Workshop", 15, 3, 10, 1199, "open"},
	},
	2: { // Mumbai
		{"Marine Drive evening walk & chaat",
			"Stroll from Nariman Point to Chowpatty at sunset. Bhel puri stop included.",
			"Walk", 17, 2, 20, 0, "open"},
		{"Kala Ghoda café hop",
			"Three cafés, three conversations. Mumbai's heritage art district in one afternoon.",
			"Coffee", 15, 3, 12, 0, "open"},
		{"Bandra Fort sunset & craft beer",
			"Golden hour at one of Mumbai's most photogenic spots, followed by cold ones nearby.",
			"Drinks", 17, 3, 16, 399, "open"},
	},
	3: { // Hyderabad
		{"Biryani & board games night",
			"Authentic dum biryani at a private dining room followed by Catan.",
			"Dinner", 19, 3, 12, 699, "open"},
		{"Durgam Cheruvu sunrise kayak",
			"Kayaking on the Secret Lake as the city wakes up. No experience needed.",
			"Adventure", 6, 2, 10, 899, "approval"},
		{"Lamakaan culture night",
			"Live music, spoken word and art at Hyderabad's coolest cultural space.",
			"Party", 19, 3, 25, 199, "open"},
	},
	4: { // Pune
		{"Koregaon Park brunch club",
			"Unlimited continental brunch, good playlists and even better conversation.",
			"Brunch", 11, 2, 16, 799, "open"},
		{"Independence Brewing craft beer tasting",
			"A guided flight of seasonal brews with the head brewer. Five tasters.",
			"Drinks", 17, 2, 14, 499, "open"},
		{"Sinhagad trek & picnic",
			"A moderate 2-hour trail with panoramic Deccan views. Packed lunch included.",
			"Adventure", 5, 5, 16, 349, "approval"},
	},
	5: { // Chennai
		{"Bessie Beach sunrise run",
			"4 km easy run along the shore followed by filter coffee at a local café.",
			"Fitness", 6, 2, 20, 0, "open"},
		{"Amethyst garden brunch",
			"Leisurely brunch in a heritage garden café. Great for solo explorers.",
			"Brunch", 10, 2, 12, 699, "open"},
	},
	6: { // Kolkata
		{"Victoria Memorial evening walk",
			"A guided walk around the Memorial gardens at dusk. History and conversation.",
			"Walk", 17, 2, 16, 0, "open"},
		{"Park Street café crawl",
			"Three iconic Kolkata cafés: Flury's, Someplace Else and Peter Cat.",
			"Coffee", 17, 3, 14, 199, "open"},
	},
	7: { // Ahmedabad
		{"Sabarmati Riverfront cycle & breakfast",
			"Morning ride along the riverfront followed by Gujarati thali breakfast.",
			"Fitness", 7, 3, 18, 0, "open"},
		{"Amdavad ni Gufa art visit",
			"Explore Husain-Doshi Gufa's surreal architecture with a local guide.",
			"Art", 10, 2, 14, 199, "open"},
	},
}

// ─── Feed ─────────────────────────────────────────────────────────────────────

// post visibility must satisfy: 'private'|'public'|'connections'|'community'
var postTexts = []struct{ body, vis string }{
	{"Found the best benne dose in Basavanagudi this morning. Worth the queue. Who's joining next Sunday?", "public"},
	{"Sunrise at Cubbon Park never gets old. Tomorrow's walk still has a few spots open 🌅", "public"},
	{"New in Delhi and already obsessed with the street food. Paranthe Wali Gali was unreal.", "public"},
	{"Our board-game night last week ran until midnight. Someone please stop me buying another Catan expansion.", "connections"},
	{"Weekend trek planning: Kudremukh or Skandagiri? Vote below.", "public"},
	{"Golden hour at Lodhi Art District — shot on a 30-year-old film camera.", "public"},
	{"Cooked dinner for six strangers tonight. Six became friends by dessert. 🍛", "public"},
	{"Five-a-side this Sunday, two spots left. Bring water and bad jokes.", "connections"},
	{"That moment when the whole table goes quiet because the biryani arrived.", "public"},
	{"Started a run club with three people last month. Eleven turned up today!", "public"},
	{"Anyone up for a pottery workshop this weekend? First-timers welcome.", "public"},
	{"Rooftop views + cold beer + friendly strangers. Perfect Saturday.", "public"},
	{"Open-mic night was unreal. Proud of everyone who performed for the first time.", "public"},
	{"Looking for a photography buddy for a Sunday street walk in Chandni Chowk.", "connections"},
	{"Made a playlist for long walks. Sharing it at tomorrow's meetup.", "public"},
	{"Tried indoor climbing for the first time and now my forearms hate me. Worth it.", "public"},
	{"Who else is up early on weekends? Let's do a sunrise walk.", "public"},
	{"The best conversations happen on the third cup of coffee.", "public"},
	{"Attempting to bake sourdough for the fourth time. Fourth time's the charm, right?", "connections"},
	{"Read recommendations for a long train journey? Fiction preferred.", "public"},
}

var commentTexts = []string{
	"Count me in!", "This looks amazing 😍", "Which place is this?",
	"Saving this for the weekend", "So true!", "I'm in for next time",
	"Love this ❤️", "Send me the details!", "Great shot!", "Same here, ha!",
}

// ─── Communities ─────────────────────────────────────────────────────────────

var communitiesByCityIdx = map[int][]struct{ name, desc string }{
	0: { // Delhi
		{"Delhi Coffee Enthusiasts", "Specialty coffee, pour-overs and the eternal filter-vs-espresso debate."},
		{"Delhi Cyclists Guild", "Weekend rides across the city — Lodhi to Mehrauli and beyond."},
		{"Delhi Founders Network", "Early-stage builders sharing wins, losses and warm introductions."},
		{"Old Delhi Food Explorers", "On the hunt for the city's best street food corners since forever."},
	},
	1: { // Bengaluru
		{"Bengaluru Coffee Snobs", "Third-wave cafés, pour-overs and the eternal filter-coffee debate."},
		{"Weekend Trekkers BLR", "Sunrise treks and easy hikes around Karnataka. All fitness levels."},
		{"Board Game Nights BLR", "Weekly game nights — Catan, Codenames, Splendor and more."},
		{"Indie Music Circle", "Open mics, jam sessions and gig buddies across Bangalore."},
	},
	2: { // Mumbai
		{"Mumbai Book Club", "Monthly meetups with rotating genres. All readers welcome."},
		{"Mumbai Runners Collective", "Long-distance runners, charity races and Marine Drive dawns."},
	},
	3: { // Hyderabad
		{"Hyderabad Foodies", "Biryani trails, irani chai and the best local bakeries."},
	},
	4: { // Pune
		{"Pune Trekkers", "Weekend day-hikes to the Sahyadris. No experience required."},
	},
}

// ─── External events ──────────────────────────────────────────────────────────

// source_url must match '^https?://' (DB constraint).
var externalEventsByCityIdx = map[int][]struct {
	title, desc, venueName, cat, url string
}{
	0: { // Delhi
		{"Delhi Comedy Festival", "Three nights of stand-up at Siri Fort Auditorium.",
			"Siri Fort Auditorium", "Party", "https://in.bookmyshow.com/"},
		{"Dilli Haat Craft Fair", "200 artisan stalls, regional cuisines and live folk music.",
			"Dilli Haat, INA", "Food", "https://www.dillihaat.net.in/"},
		{"Qutb Festival of Classical Music", "Sunrise and sunset performances at Qutb Minar.",
			"Qutb Minar Grounds", "Music", "https://insider.in/"},
		{"Startup Delhi Demo Day", "Pitches, fireside chats and open networking.",
			"IIT Delhi Auditorium", "Networking", "https://www.startupindia.gov.in/"},
	},
	1: { // Bengaluru
		{"Bangalore Comedy Festival", "Two nights of stand-up from India's finest.",
			"Phoenix Marketcity, Whitefield", "Party", "https://in.bookmyshow.com/"},
		{"Sunday Soul Sante Market", "Handmade goods, food stalls and live music.",
			"Jayamahal Palace Hotel", "Food", "https://www.sundaysoulsante.com/"},
		{"Cubbon Park Heritage Walk", "Guided historical walk through colonial-era buildings.",
			"Cubbon Park, Bengaluru", "Adventure", "https://insider.in/"},
	},
	2: { // Mumbai
		{"Kala Ghoda Arts Festival", "Nine days of art, performance and installations in South Mumbai.",
			"Kala Ghoda, Fort", "Art", "https://www.kalaghodaassociation.com/"},
		{"MTV Hustle Mumbai", "India's biggest hip-hop showcase.",
			"NSCI Dome, Worli", "Music", "https://insider.in/"},
	},
}

// ─── main ─────────────────────────────────────────────────────────────────────

func main() {
	keeper := flag.String("keeper", "", "your user UUID (its own rows are never modified)")
	cityFlag := flag.String("city", "New Delhi", "name of the keeper's city — must be in allCities")
	cleanAll := flag.Bool("clean-all", false, "wipe ALL non-keeper data before seeding (full reset)")
	flag.Parse()

	if env := os.Getenv("APP_ENV"); env != "" && env != "dev" {
		fatal(fmt.Errorf("refusing to run when APP_ENV=%s", env))
	}
	if *keeper == "" {
		fatal(fmt.Errorf("-keeper <user-uuid> is required"))
	}

	ctx := context.Background()
	pool, err := pgxpool.New(ctx, config.Load().DatabaseURL)
	if err != nil {
		fatal(err)
	}
	defer pool.Close()

	tx, err := pool.Begin(ctx)
	if err != nil {
		fatal(err)
	}
	defer tx.Rollback(ctx)

	s := &seeder{
		ctx:    ctx,
		tx:     tx,
		rng:    rand.New(rand.NewSource(42)),
		keeper: *keeper,
		now:    time.Now(),
	}

	steps := []struct {
		name string
		fn   func() error
	}{
		{"clean previous seed data", func() error { return s.clean(*cleanAll) }},
		{"upsert cities & load categories", func() error { return s.reference(*cityFlag) }},
		{"create seed people", s.seedPeople},
		{"create venues & plans", s.seedPlans},
		{"create past plans & reviews", s.seedHistory},
		{"wire social graph", s.seedGraph},
		{"create posts & stories", s.seedFeed},
		{"create DM chats", s.seedChats},
		{"create communities & external events", s.seedCommunitiesEvents},
	}
	for _, st := range steps {
		if err := st.fn(); err != nil {
			fatal(fmt.Errorf("%s: %w", st.name, err))
		}
		fmt.Printf("  ✓ %s\n", st.name)
	}
	if err := tx.Commit(ctx); err != nil {
		fatal(err)
	}
	fmt.Printf("\ndone: %d users | %d plans | %d posts | keeper=%s city=%s\n",
		len(s.userIDs), s.planCount, s.postCount, *keeper, *cityFlag)
}

// ─── seeder ───────────────────────────────────────────────────────────────────

type seeder struct {
	ctx           context.Context
	tx            pgx.Tx
	rng           *rand.Rand
	keeper        string
	now           time.Time
	cityIDs       []string          // index-aligned with allCities
	keeperCityIdx int               // which allCities index the keeper belongs to
	userIDs       []string          // index-aligned with people[]
	planCount     int
	postCount     int
	cats          map[string]string // category name → UUID
	venueIDs      map[int][]string  // cityIdx → []venue UUID
	keeperPlanIDs []string          // up to 2 plan IDs the keeper is booked on
}

func (s *seeder) exec(sql string, args ...any) error {
	_, err := s.tx.Exec(s.ctx, sql, args...)
	return err
}

func (s *seeder) one(sql string, args ...any) (string, error) {
	var id string
	return id, s.tx.QueryRow(s.ctx, sql, args...).Scan(&id)
}

// savepoint executes sql in a nested savepoint and ignores errors (used when
// FK constraints may prevent deletion of some reference rows).
func (s *seeder) savepoint(sql string, args ...any) {
	sp, err := s.tx.Begin(s.ctx)
	if err != nil {
		return
	}
	if _, err := sp.Exec(s.ctx, sql, args...); err != nil {
		_ = sp.Rollback(s.ctx)
		return
	}
	_ = sp.Commit(s.ctx)
}

// ─── clean ────────────────────────────────────────────────────────────────────

const seedEmailFilter = `(SELECT id FROM users WHERE email LIKE '%@seed.hivemind.local')`

// protectedAppAccount is the app's own always-on test account (live2-h-6866@example.com).
// -clean-all must never delete or modify it, regardless of which -keeper is passed.
const protectedAppAccount = "4cc094c1-a4d0-4bfa-8da4-67776d97788a"

func (s *seeder) clean(all bool) error {
	// Delete seed rows in FK dependency order (child before parent).
	ordered := []string{
		`DELETE FROM external_events       WHERE source = 'seed'`,
		`DELETE FROM story_likes           WHERE user_id   IN ` + seedEmailFilter,
		`DELETE FROM story_views           WHERE viewer_id IN ` + seedEmailFilter,
		`DELETE FROM stories               WHERE author_id IN ` + seedEmailFilter,
		`DELETE FROM profile_views         WHERE viewer_id IN ` + seedEmailFilter + ` OR viewed_id IN ` + seedEmailFilter,
		`DELETE FROM messages              WHERE sender_id IN ` + seedEmailFilter,
		`DELETE FROM chat_members          WHERE user_id   IN ` + seedEmailFilter,
		`DELETE FROM availability_windows  WHERE user_id IN ` + seedEmailFilter,
		`DELETE FROM chat_rooms WHERE id IN (SELECT room_id FROM chat_members WHERE user_id IN ` + seedEmailFilter + `)`,
		`DELETE FROM post_saves            WHERE user_id   IN ` + seedEmailFilter,
		`DELETE FROM plan_saves            WHERE user_id   IN ` + seedEmailFilter,
		`DELETE FROM likes                 WHERE user_id   IN ` + seedEmailFilter,
		`DELETE FROM comments              WHERE author_id IN ` + seedEmailFilter,
		`DELETE FROM post_media            WHERE post_id   IN (SELECT id FROM posts WHERE author_id IN ` + seedEmailFilter + `)`,
		`DELETE FROM posts                 WHERE author_id IN ` + seedEmailFilter,
		`DELETE FROM community_members     WHERE user_id   IN ` + seedEmailFilter,
		`DELETE FROM communities           WHERE owner_id  IN ` + seedEmailFilter,
		`DELETE FROM reviews               WHERE user_id   IN ` + seedEmailFilter,
		`DELETE FROM refunds               WHERE payment_id IN (SELECT id FROM payments WHERE order_id IN (SELECT id FROM orders WHERE booking_id IN (SELECT id FROM bookings WHERE user_id IN ` + seedEmailFilter + ` OR plan_id IN (SELECT id FROM plans WHERE host_id IN ` + seedEmailFilter + `))))`,
		`DELETE FROM receipts              WHERE payment_id IN (SELECT id FROM payments WHERE order_id IN (SELECT id FROM orders WHERE booking_id IN (SELECT id FROM bookings WHERE user_id IN ` + seedEmailFilter + ` OR plan_id IN (SELECT id FROM plans WHERE host_id IN ` + seedEmailFilter + `))))`,
		`DELETE FROM disputes              WHERE payment_id IN (SELECT id FROM payments WHERE order_id IN (SELECT id FROM orders WHERE booking_id IN (SELECT id FROM bookings WHERE user_id IN ` + seedEmailFilter + ` OR plan_id IN (SELECT id FROM plans WHERE host_id IN ` + seedEmailFilter + `))))`,
		`DELETE FROM credit_ledger         WHERE order_id IN (SELECT id FROM orders WHERE booking_id IN (SELECT id FROM bookings WHERE user_id IN ` + seedEmailFilter + ` OR plan_id IN (SELECT id FROM plans WHERE host_id IN ` + seedEmailFilter + `)))`,
		`DELETE FROM credit_ledger         WHERE user_id IN ` + seedEmailFilter,
		`DELETE FROM payments              WHERE order_id IN (SELECT id FROM orders WHERE booking_id IN (SELECT id FROM bookings WHERE user_id IN ` + seedEmailFilter + ` OR plan_id IN (SELECT id FROM plans WHERE host_id IN ` + seedEmailFilter + `)))`,
		`DELETE FROM orders                WHERE booking_id IN (SELECT id FROM bookings WHERE user_id IN ` + seedEmailFilter + ` OR plan_id IN (SELECT id FROM plans WHERE host_id IN ` + seedEmailFilter + `))`,
		`DELETE FROM bookings              WHERE user_id   IN ` + seedEmailFilter + ` OR plan_id IN (SELECT id FROM plans WHERE host_id IN ` + seedEmailFilter + `)`,
		`DELETE FROM connections           WHERE requester_id IN ` + seedEmailFilter + ` OR recipient_id IN ` + seedEmailFilter,
		`DELETE FROM sos_events            WHERE plan_id IN (SELECT id FROM plans WHERE host_id IN ` + seedEmailFilter + ` OR venue_id IN (SELECT id FROM venues WHERE owner_host_id IN ` + seedEmailFilter + `))`,
		`DELETE FROM sos_events            WHERE user_id IN ` + seedEmailFilter,
		`DELETE FROM promoted_listings     WHERE host_id IN ` + seedEmailFilter + ` OR plan_id IN (SELECT id FROM plans WHERE host_id IN ` + seedEmailFilter + ` OR venue_id IN (SELECT id FROM venues WHERE owner_host_id IN ` + seedEmailFilter + `))`,
		`DELETE FROM plans                 WHERE host_id   IN ` + seedEmailFilter + ` OR venue_id IN (SELECT id FROM venues WHERE owner_host_id IN ` + seedEmailFilter + `)`,
		`DELETE FROM venues                WHERE owner_host_id IN ` + seedEmailFilter,
		`DELETE FROM checkins              WHERE checked_in_by IN ` + seedEmailFilter,
		`DELETE FROM swipes                WHERE actor_id  IN ` + seedEmailFilter + ` OR target_id IN ` + seedEmailFilter,
		`DELETE FROM payouts               WHERE payout_account_id IN (SELECT id FROM payout_accounts WHERE host_id IN ` + seedEmailFilter + `)`,
		`DELETE FROM payout_accounts       WHERE host_id IN ` + seedEmailFilter,
		`DELETE FROM appeals               WHERE user_id IN ` + seedEmailFilter,
		`DELETE FROM sanctions             WHERE user_id IN ` + seedEmailFilter,
		`DELETE FROM moderation_cases      WHERE report_id IN (SELECT id FROM reports WHERE reporter_id IN ` + seedEmailFilter + `)`,
		`DELETE FROM reports               WHERE reporter_id IN ` + seedEmailFilter,
		`DELETE FROM audit_logs            WHERE actor_id IN ` + seedEmailFilter + ` OR actor_id IS NULL`,
		`DELETE FROM blocks                WHERE user_id IN ` + seedEmailFilter + ` OR blocked_user_id IN ` + seedEmailFilter,
		`DELETE FROM referrals             WHERE referrer_id IN ` + seedEmailFilter + ` OR referee_id IN ` + seedEmailFilter,
		`DELETE FROM profile_photos        WHERE user_id   IN ` + seedEmailFilter,
		`DELETE FROM user_preferences      WHERE user_id   IN ` + seedEmailFilter,
		`DELETE FROM user_profiles         WHERE user_id   IN ` + seedEmailFilter,
		`DELETE FROM consents              WHERE user_id   IN ` + seedEmailFilter,
		`DELETE FROM users                 WHERE email LIKE '%@seed.hivemind.local'`,
	}
	for _, q := range ordered {
		if err := s.exec(q); err != nil {
			return fmt.Errorf("clean: %.70s — %w", q, err)
		}
	}

	if all {
		fmt.Println("  (-clean-all) wiping remaining non-keeper data…")
		// Disable append-only no-delete rules so we can clean FK-referenced rows
		// (audit_logs.actor_id -> users; without this the DELETE below is a silent
		// no-op per the rule's DO INSTEAD NOTHING, and the later `DELETE FROM users`
		// fails on audit_logs_actor_id_fkey).
		if _, err := s.tx.Exec(s.ctx, `ALTER TABLE credit_ledger DISABLE RULE credit_ledger_no_delete`); err != nil {
			return fmt.Errorf("disable credit_ledger rule: %w", err)
		}
		if _, err := s.tx.Exec(s.ctx, `ALTER TABLE audit_logs DISABLE RULE audit_logs_no_delete`); err != nil {
			return fmt.Errorf("disable audit_logs rule: %w", err)
		}
		defer func() {
			_, _ = s.tx.Exec(s.ctx, `ALTER TABLE credit_ledger ENABLE RULE credit_ledger_no_delete`)
			_, _ = s.tx.Exec(s.ctx, `ALTER TABLE audit_logs ENABLE RULE audit_logs_no_delete`)
		}()

		// protected accounts are excluded from every wipe below, not just the keeper:
		// the app's own always-on test account must survive resets too.
		protected := []string{s.keeper, protectedAppAccount}

		extra := []string{
			`DELETE FROM external_events   WHERE source <> 'seed'`,
			`DELETE FROM story_likes       WHERE user_id   <> ALL($1::uuid[])`,
			`DELETE FROM story_views       WHERE viewer_id <> ALL($1::uuid[])`,
			`DELETE FROM stories           WHERE author_id <> ALL($1::uuid[])`,
			`DELETE FROM profile_views     WHERE viewer_id <> ALL($1::uuid[]) AND viewed_id <> ALL($1::uuid[])`,
			`DELETE FROM messages          WHERE sender_id <> ALL($1::uuid[])`,
			`DELETE FROM chat_members      WHERE user_id   <> ALL($1::uuid[])`,
			`DELETE FROM availability_windows WHERE user_id <> ALL($1::uuid[])`,
			`DELETE FROM chat_rooms        WHERE id NOT IN (SELECT room_id FROM chat_members WHERE user_id = ANY($1::uuid[]))`,
			`DELETE FROM post_saves        WHERE user_id   <> ALL($1::uuid[])`,
			`DELETE FROM plan_saves        WHERE user_id   <> ALL($1::uuid[])`,
			`DELETE FROM likes             WHERE user_id   <> ALL($1::uuid[])`,
			`DELETE FROM comments          WHERE author_id <> ALL($1::uuid[])`,
			`DELETE FROM post_media        WHERE post_id   IN (SELECT id FROM posts WHERE author_id <> ALL($1::uuid[]))`,
			`DELETE FROM posts             WHERE author_id <> ALL($1::uuid[])`,
			`DELETE FROM community_members WHERE user_id   <> ALL($1::uuid[])`,
			`DELETE FROM communities       WHERE owner_id  <> ALL($1::uuid[])`,
			`DELETE FROM reviews           WHERE user_id   <> ALL($1::uuid[])`,
			`DELETE FROM refunds           WHERE payment_id IN (SELECT id FROM payments WHERE order_id IN (SELECT id FROM orders WHERE booking_id IN (SELECT id FROM bookings WHERE user_id <> ALL($1::uuid[]) AND plan_id NOT IN (SELECT id FROM plans WHERE host_id = ANY($1::uuid[])))))`,
			`DELETE FROM receipts          WHERE payment_id IN (SELECT id FROM payments WHERE order_id IN (SELECT id FROM orders WHERE booking_id IN (SELECT id FROM bookings WHERE user_id <> ALL($1::uuid[]) AND plan_id NOT IN (SELECT id FROM plans WHERE host_id = ANY($1::uuid[])))))`,
			`DELETE FROM disputes          WHERE payment_id IN (SELECT id FROM payments WHERE order_id IN (SELECT id FROM orders WHERE booking_id IN (SELECT id FROM bookings WHERE user_id <> ALL($1::uuid[]) AND plan_id NOT IN (SELECT id FROM plans WHERE host_id = ANY($1::uuid[])))))`,
			`DELETE FROM credit_ledger     WHERE order_id IN (SELECT id FROM orders WHERE booking_id IN (SELECT id FROM bookings WHERE user_id <> ALL($1::uuid[]) AND plan_id NOT IN (SELECT id FROM plans WHERE host_id = ANY($1::uuid[]))))`,
			`DELETE FROM credit_ledger     WHERE user_id <> ALL($1::uuid[])`,
			`DELETE FROM events            WHERE user_id <> ALL($1::uuid[])`,
			`DELETE FROM attribution       WHERE user_id <> ALL($1::uuid[])`,
			`DELETE FROM recommendation_feedback WHERE user_id <> ALL($1::uuid[])`,
			`DELETE FROM sos_events        WHERE user_id <> ALL($1::uuid[])`,
			`DELETE FROM checkins          WHERE checked_in_by <> ALL($1::uuid[])`,
			`DELETE FROM payments          WHERE order_id IN (SELECT id FROM orders WHERE booking_id IN (SELECT id FROM bookings WHERE user_id <> ALL($1::uuid[]) AND plan_id NOT IN (SELECT id FROM plans WHERE host_id = ANY($1::uuid[]))))`,
			`DELETE FROM orders            WHERE booking_id IN (SELECT id FROM bookings WHERE user_id <> ALL($1::uuid[]) AND plan_id NOT IN (SELECT id FROM plans WHERE host_id = ANY($1::uuid[])))`,
			`DELETE FROM bookings          WHERE user_id   <> ALL($1::uuid[]) AND plan_id NOT IN (SELECT id FROM plans WHERE host_id = ANY($1::uuid[]))`,
			`DELETE FROM connections       WHERE requester_id <> ALL($1::uuid[]) AND recipient_id <> ALL($1::uuid[])`,
			`DELETE FROM sos_events        WHERE plan_id IN (SELECT id FROM plans WHERE host_id <> ALL($1::uuid[]) OR venue_id IN (SELECT id FROM venues WHERE owner_host_id IS NULL OR owner_host_id <> ALL($1::uuid[])))`,
			`DELETE FROM promoted_listings WHERE host_id <> ALL($1::uuid[]) OR plan_id IN (SELECT id FROM plans WHERE host_id <> ALL($1::uuid[]) OR venue_id IN (SELECT id FROM venues WHERE owner_host_id IS NULL OR owner_host_id <> ALL($1::uuid[])))`,
			`DELETE FROM plans             WHERE host_id   <> ALL($1::uuid[]) OR venue_id IN (SELECT id FROM venues WHERE owner_host_id IS NULL OR owner_host_id <> ALL($1::uuid[]))`,
			`DELETE FROM venues            WHERE owner_host_id IS NULL OR owner_host_id <> ALL($1::uuid[])`,
			`DELETE FROM swipes            WHERE actor_id  <> ALL($1::uuid[]) AND target_id <> ALL($1::uuid[])`,
			`DELETE FROM payouts           WHERE payout_account_id IN (SELECT id FROM payout_accounts WHERE host_id <> ALL($1::uuid[]))`,
			`DELETE FROM payout_accounts   WHERE host_id <> ALL($1::uuid[])`,
			`DELETE FROM appeals           WHERE user_id <> ALL($1::uuid[])`,
			`DELETE FROM sanctions         WHERE user_id <> ALL($1::uuid[])`,
			`DELETE FROM moderation_cases  WHERE report_id IN (SELECT id FROM reports WHERE reporter_id <> ALL($1::uuid[]))`,
			`DELETE FROM reports           WHERE reporter_id <> ALL($1::uuid[])`,
			`DELETE FROM audit_logs        WHERE actor_id <> ALL($1::uuid[])`,
			`DELETE FROM blocks            WHERE user_id <> ALL($1::uuid[]) OR blocked_user_id <> ALL($1::uuid[])`,
			`DELETE FROM referrals         WHERE referrer_id <> ALL($1::uuid[]) OR referee_id <> ALL($1::uuid[])`,
			`DELETE FROM profile_photos    WHERE user_id   <> ALL($1::uuid[])`,
			`DELETE FROM user_preferences  WHERE user_id   <> ALL($1::uuid[])`,
			`DELETE FROM user_profiles     WHERE user_id   <> ALL($1::uuid[])`,
			`DELETE FROM consents          WHERE user_id   <> ALL($1::uuid[])`,
			// The remaining users(id) FKs aren't ON DELETE CASCADE, so they must be
			// cleared/removed before the final DELETE FROM users below.
			`DELETE FROM subscriptions     WHERE user_id <> ALL($1::uuid[])`,
			`DELETE FROM staff_totp        WHERE user_id <> ALL($1::uuid[])`,
			`DELETE FROM plan_invites      WHERE invited_by <> ALL($1::uuid[])`,
			`UPDATE availability_windows    SET matched_with_user_id = NULL WHERE matched_with_user_id <> ALL($1::uuid[])`,
			`UPDATE sos_events              SET acknowledged_by = NULL WHERE acknowledged_by <> ALL($1::uuid[])`,
			`UPDATE plan_join_requests      SET decided_by = NULL WHERE decided_by <> ALL($1::uuid[])`,
			`UPDATE community_join_requests SET invited_by = NULL WHERE invited_by <> ALL($1::uuid[])`,
			`UPDATE community_join_requests SET decided_by = NULL WHERE decided_by <> ALL($1::uuid[])`,
			`UPDATE verification_requests   SET reviewed_by = NULL WHERE reviewed_by <> ALL($1::uuid[])`,
			`UPDATE sanctions               SET issued_by = NULL WHERE issued_by <> ALL($1::uuid[])`,
			`UPDATE appeals                 SET decided_by = NULL WHERE decided_by <> ALL($1::uuid[])`,
			`DELETE FROM users             WHERE id <> ALL($1::uuid[])`,
		}
		for _, q := range extra {
			var err error
			if strings.Contains(q, "$1") {
				_, err = s.tx.Exec(s.ctx, q, protected)
			} else {
				_, err = s.tx.Exec(s.ctx, q)
			}
			if err != nil {
				return fmt.Errorf("clean-all: %.70s — %w", q, err)
			}
		}
		// Wipe junk test cities (keep cities we are about to create).
		if _, err := s.tx.Exec(s.ctx, `DELETE FROM cities WHERE name ~ '(Test|Meet City|Other [0-9]+|Live Ev|Intent City|Home City|Travel City|Admin City|Event City|Up City|NewLaunch|Grpcurl|P5Home)'`); err != nil {
			return fmt.Errorf("clean-all junk cities: %w", err)
		}
	}
	return nil
}

// ─── reference ────────────────────────────────────────────────────────────────

// reference upserts all Indian cities, updates the keeper's city_id,
// drops leftover test junk, and loads the category name→ID map.
func (s *seeder) reference(keeperCityName string) error {
	// Find the keeper's city index.
	s.keeperCityIdx = -1
	for i, c := range allCities {
		if strings.EqualFold(c.name, keeperCityName) {
			s.keeperCityIdx = i
			break
		}
	}
	if s.keeperCityIdx == -1 {
		return fmt.Errorf("city %q not found in allCities list", keeperCityName)
	}

	// Read keeper's current city_id (may be '' if not set yet).
	var keeperCityID string
	_ = s.tx.QueryRow(s.ctx, `SELECT COALESCE(city_id::text,'') FROM users WHERE id = $1`, s.keeper).Scan(&keeperCityID)
	if keeperCityID == "" {
		// Keeper doesn't exist yet; that's a problem.
		row, err := s.one(`SELECT id::text FROM users WHERE id = $1`, s.keeper)
		if err != nil || row == "" {
			return fmt.Errorf("keeper %s not found in users table — run the app first to create your account", s.keeper)
		}
	}

	// Upsert all cities.
	s.cityIDs = make([]string, len(allCities))
	for i, c := range allCities {
		var id string
		_ = s.tx.QueryRow(s.ctx, `SELECT id::text FROM cities WHERE name = $1`, c.name).Scan(&id)
		var err error
		if id == "" {
			id, err = s.one(`
				INSERT INTO cities (name, state, country, status, timezone, centroid)
				VALUES ($1, $2, 'IN', 'active', $3, ST_SetSRID(ST_MakePoint($4,$5), 4326)::geography)
				RETURNING id::text`,
				c.name, c.state, c.tz, c.lng, c.lat)
			if err != nil {
				return fmt.Errorf("insert city %s: %w", c.name, err)
			}
		} else {
			// Ensure existing row has correct coords, status and tz.
			if err := s.exec(`
				UPDATE cities
				SET state=$2, country='IN', status='active', timezone=$3,
				    centroid=ST_SetSRID(ST_MakePoint($4,$5),4326)::geography
				WHERE id=$1`,
				id, c.state, c.tz, c.lng, c.lat); err != nil {
				return fmt.Errorf("update city %s: %w", c.name, err)
			}
		}
		s.cityIDs[i] = id
	}

	// If keeper already had a city, update that row to match the selected city
	// definition and point cityIDs to it (avoids having two rows for Delhi).
	if keeperCityID != "" && keeperCityID != s.cityIDs[s.keeperCityIdx] {
		kc := allCities[s.keeperCityIdx]
		if err := s.exec(`
			UPDATE cities
			SET name=$2, state=$3, country='IN', status='active', timezone=$4,
			    centroid=ST_SetSRID(ST_MakePoint($5,$6),4326)::geography
			WHERE id=$1`,
			keeperCityID, kc.name, kc.state, kc.tz, kc.lng, kc.lat); err != nil {
			return err
		}
		// Merge: re-point any users on the new canonical city to the keeper's city row.
		if err := s.exec(`UPDATE users SET city_id=$1 WHERE city_id=$2`,
			keeperCityID, s.cityIDs[s.keeperCityIdx]); err != nil {
			return err
		}
		s.savepoint(`DELETE FROM cities WHERE id=$1`, s.cityIDs[s.keeperCityIdx])
		s.cityIDs[s.keeperCityIdx] = keeperCityID
	}
	// Ensure keeper's city_id is set.
	if err := s.exec(`UPDATE users SET city_id=$2 WHERE id=$1`, s.keeper, s.cityIDs[s.keeperCityIdx]); err != nil {
		return err
	}

	// Drop leftover junk test cities.
	junkRows, err := s.tx.Query(s.ctx,
		`SELECT id::text FROM cities WHERE name ~ '(Test|Meet City|Other [0-9]+|Live Ev|Intent City|Home City|Travel City|Admin City|Event City|Up City|NewLaunch|Grpcurl|P5Home)'`)
	if err != nil {
		return err
	}
	var junk []string
	for junkRows.Next() {
		var id string
		junkRows.Scan(&id)
		junk = append(junk, id)
	}
	junkRows.Close()
	for _, id := range junk {
		s.savepoint(`DELETE FROM cities WHERE id=$1`, id)
	}

	// Load category map. Migration 0038 inserts the canonical set; 0047 adds
	// Drinks/Dinner/Brunch/Walk/Party/Workshop. We rely on those rows existing.
	s.cats = map[string]string{}
	catRows, err := s.tx.Query(s.ctx, `SELECT name, id::text FROM categories`)
	if err != nil {
		return err
	}
	defer catRows.Close()
	for catRows.Next() {
		var n, id string
		catRows.Scan(&n, &id)
		s.cats[n] = id
	}
	return nil
}

// ─── seedPeople ───────────────────────────────────────────────────────────────

func (s *seeder) seedPeople() error {
	for i, p := range people {
		email := strings.ToLower(p.first+"."+p.last) + seedDomain
		dob := fmt.Sprintf("%d-%02d-%02d", p.born, 1+s.rng.Intn(12), 1+s.rng.Intn(28))
		cityID := s.cityIDs[p.cityIdx]

		// users: no password_hash (dropped in migration 0019 — app is OAuth only).
		id, err := s.one(`
			INSERT INTO users (email, city_id, date_of_birth, age_verified, status)
			VALUES ($1, $2, $3::date, true, 'active')
			RETURNING id::text`,
			email, cityID, dob)
		if err != nil {
			return fmt.Errorf("insert user %s: %w", email, err)
		}
		s.userIDs = append(s.userIDs, id)

		// consents — term version from the app's CurrentTermsVersion constant.
		if err := s.exec(`
			INSERT INTO consents (user_id, consent_type)
			VALUES ($1, 'terms:'||$2::text) ON CONFLICT DO NOTHING`,
			id, users.CurrentTermsVersion); err != nil {
			return err
		}

		// user_profiles — verification_status is a DB ENUM; 'unverified' is the default.
		interests := pick(s.rng, interestPool, 6+s.rng.Intn(4)) // always >= 5 for Meet deck
		hobbies := pick(s.rng, hobbyPool, 3+s.rng.Intn(3))
		var selfieVerifiedAt any // NULL for most; set for ~40%
		if i%5 < 2 {
			selfieVerifiedAt = s.now.Add(-time.Duration(24*(1+s.rng.Intn(30))) * time.Hour)
		}
		if err := s.exec(`
			INSERT INTO user_profiles
			    (user_id, display_name, bio, occupation, education, gender,
			     interests, hobbies, languages, selfie_verified_at)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`,
			id, p.first+" "+p.last, p.bio, p.job, p.edu, p.gender,
			interests, hobbies, []string{"English", "Hindi"}, selfieVerifiedAt); err != nil {
			return fmt.Errorf("insert profile %s: %w", email, err)
		}

		// user_preferences — intents are free-form text[], validated by the app layer.
		intents := pick(s.rng, intentPool, 1+s.rng.Intn(2))
		if err := s.exec(`
			INSERT INTO user_preferences (user_id, intents) VALUES ($1,$2)`,
			id, intents); err != nil {
			return err
		}

		// profile_photos — uses randomuser.me (portrait) + picsum (lifestyle).
		// Columns: url, thumb_url, position, width, height (added migration 0046).
		g := "women"
		if p.gender == "male" {
			g = "men"
		}
		n := (i*7)%90 + 1
		photos := [][2]string{
			{
				fmt.Sprintf("https://randomuser.me/api/portraits/%s/%d.jpg", g, n),
				fmt.Sprintf("https://randomuser.me/api/portraits/%s/%d.jpg", g, n),
			},
			{
				fmt.Sprintf("https://picsum.photos/seed/%s-a/800/1000", strings.ToLower(p.first)),
				fmt.Sprintf("https://picsum.photos/seed/%s-a/300/375", strings.ToLower(p.first)),
			},
			{
				fmt.Sprintf("https://picsum.photos/seed/%s-b/800/1000", strings.ToLower(p.first)),
				fmt.Sprintf("https://picsum.photos/seed/%s-b/300/375", strings.ToLower(p.first)),
			},
		}
		for pos, ph := range photos {
			if err := s.exec(`
				INSERT INTO profile_photos (user_id, url, thumb_url, position, width, height)
				VALUES ($1,$2,$3,$4,800,1000)`, id, ph[0], ph[1], pos); err != nil {
				return err
			}
		}
	}
	return nil
}

// ─── seedPlans ────────────────────────────────────────────────────────────────

func (s *seeder) seedPlans() error {
	s.venueIDs = make(map[int][]string)
	dayOffsets := []int{0, 1, 2, 3, 4, 5, 7, 8, 10, 12, 14, 15, 17, 20, 22, 25, 27}

	for cityIdx, vList := range venuesByCityIdx {
		if cityIdx >= len(s.cityIDs) {
			continue
		}
		cityID := s.cityIDs[cityIdx]
		cityUids := s.usersInCity(cityIdx)
		if len(cityUids) == 0 {
			continue
		}
		// Create venues.
		for _, v := range vList {
			ownerIdx := cityUids[s.rng.Intn(len(cityUids))]
			vid, err := s.one(`
				INSERT INTO venues (city_id, name, address, location, capacity, active, owner_host_id)
				VALUES ($1,$2,$3, ST_SetSRID(ST_MakePoint($4,$5),4326)::geography, $6, true, $7)
				RETURNING id::text`,
				cityID, v.name, v.addr, v.lng, v.lat,
				40+s.rng.Intn(60), s.userIDs[ownerIdx])
			if err != nil {
				return fmt.Errorf("venue %s: %w", v.name, err)
			}
			s.venueIDs[cityIdx] = append(s.venueIDs[cityIdx], vid)
		}

		// Create plans.
		pList := plansByCityIdx[cityIdx]
		for i, t := range pList {
			hostIdx := cityUids[(i*3)%len(cityUids)]
			vi := s.rng.Intn(len(s.venueIDs[cityIdx]))
			vDef := vList[vi]
			off := dayOffsets[i%len(dayOffsets)]
			start := time.Date(s.now.Year(), s.now.Month(), s.now.Day(),
				t.hour, 0, 0, 0, time.Local).AddDate(0, 0, off)
			if start.Before(s.now.Add(2 * time.Hour)) {
				start = start.AddDate(0, 0, 1)
			}
			slug := fmt.Sprintf("plan_%d_%d", cityIdx, i)

			// plans: review_status='approved' so the row appears in plans_discoverable view.
			// join_mode and visibility use their respective ENUMs.
			planID, err := s.one(`
				INSERT INTO plans
				    (city_id, host_id, venue_id, title, description, category_id,
				     starts_at, ends_at, capacity, price_minor, currency,
				     status, join_mode, visibility, location,
				     cover_url, cover_thumb_url, review_status)
				VALUES
				    ($1,$2,$3,$4,$5,$6, $7,$8,$9,$10,'INR',
				     'published',$11::plan_join_mode,'public',
				     ST_SetSRID(ST_MakePoint($12,$13),4326)::geography,
				     $14,$15,'approved')
				RETURNING id::text`,
				cityID, s.userIDs[hostIdx], s.venueIDs[cityIdx][vi],
				t.title, t.desc, nullableStr(s.cats[t.cat]),
				start, start.Add(time.Duration(t.dur)*time.Hour),
				t.cap, t.priceINR*100,
				t.join,
				vDef.lng, vDef.lat,
				"https://picsum.photos/seed/"+slug+"/800/450",
				"https://picsum.photos/seed/"+slug+"/300/170")
			if err != nil {
				return fmt.Errorf("plan %s: %w", t.title, err)
			}
			s.planCount++

			// Fill a random fraction of seats with city-local users.
			taken := 1 + s.rng.Intn(max(1, t.cap*2/3))
			perm := s.rng.Perm(len(cityUids))
			filled := 0
			for _, j := range perm {
				if filled >= taken || cityUids[j] == hostIdx {
					continue
				}
				uid := s.userIDs[cityUids[j]]
				if err := s.exec(`
					INSERT INTO bookings
					    (plan_id, user_id, status, price_minor, currency, idempotency_key)
					VALUES ($1,$2,'confirmed',$3,'INR',$4)`,
					planID, uid, t.priceINR*100,
					"seed-"+planID+"-"+uid); err != nil {
					return err
				}
				filled++
			}

			// Keeper joins up to 2 open plans in their home city.
			if cityIdx == s.keeperCityIdx && t.join == "open" && len(s.keeperPlanIDs) < 2 {
				if err := s.exec(`
					INSERT INTO bookings
					    (plan_id, user_id, status, price_minor, currency, idempotency_key)
					VALUES ($1,$2,'confirmed',$3,'INR',$4) ON CONFLICT DO NOTHING`,
					planID, s.keeper, t.priceINR*100, "seed-"+planID+"-keeper"); err != nil {
					return err
				}
				s.keeperPlanIDs = append(s.keeperPlanIDs, planID)
			}

			// Sync confirmed_count.
			if err := s.exec(`
				UPDATE plans
				SET confirmed_count=(SELECT count(*) FROM bookings WHERE plan_id=$1 AND status='confirmed')
				WHERE id=$1`, planID); err != nil {
				return err
			}
		}
	}
	return nil
}

// ─── seedHistory ──────────────────────────────────────────────────────────────

var reviewComments = []string{
	"Great crowd and very well organised!", "Met some lovely people. Will come again.",
	"Good vibes, a bit crowded.", "Host was warm and welcoming.",
	"Loved the venue and the conversations.", "Fun evening — thanks for hosting!",
	"Well planned, started on time.", "Would definitely attend again.",
}

// seedHistory creates completed past plans with attended bookings and reviews
// so host rating computations (avg over reviews) have real data.
func (s *seeder) seedHistory() error {
	ratings := []int{5, 5, 4, 4, 5, 3, 4, 5}
	for hostIdx, p := range people {
		if hostIdx >= len(s.userIDs) || hostIdx%6 == 5 {
			continue // every 6th person is brand new — no ratings yet
		}
		cityID := s.cityIDs[p.cityIdx]
		vids := s.venueIDs[p.cityIdx]
		if len(vids) == 0 {
			continue
		}
		pList := plansByCityIdx[p.cityIdx]
		if len(pList) == 0 {
			pList = plansByCityIdx[1] // fallback to Bengaluru templates
		}
		cityUids := s.usersInCity(p.cityIdx)

		for k := 0; k < 1+hostIdx%2; k++ {
			t := pList[(hostIdx*3+k)%len(pList)]
			start := time.Date(s.now.Year(), s.now.Month(), s.now.Day(),
				t.hour, 0, 0, 0, time.Local).AddDate(0, 0, -(4 + hostIdx*2 + k*9))
			vi := s.rng.Intn(len(vids))
			vDef := venuesByCityIdx[p.cityIdx]
			if len(vDef) == 0 {
				vDef = venuesByCityIdx[1]
			}
			vv := vDef[vi%len(vDef)]

			planID, err := s.one(`
				INSERT INTO plans
				    (city_id, host_id, venue_id, title, description, category_id,
				     starts_at, ends_at, capacity, price_minor, currency,
				     status, join_mode, visibility, location, review_status)
				VALUES
				    ($1,$2,$3,$4,$5,$6, $7,$8,$9,$10,'INR',
				     'completed','open','public',
				     ST_SetSRID(ST_MakePoint($11,$12),4326)::geography,
				     'approved')
				RETURNING id::text`,
				cityID, s.userIDs[hostIdx], vids[vi],
				t.title, t.desc, nullableStr(s.cats[t.cat]),
				start, start.Add(time.Duration(t.dur)*time.Hour),
				t.cap, t.priceINR*100, vv.lng, vv.lat)
			if err != nil {
				return err
			}

			attendees := cityUids
			if len(attendees) == 0 {
				attendees = s.allIdxs()
			}
			n := 0
			for _, j := range s.rng.Perm(len(attendees)) {
				if attendees[j] == hostIdx || n >= 3+s.rng.Intn(5) {
					continue
				}
				uid := s.userIDs[attendees[j]]
				bID, err := s.one(`
					INSERT INTO bookings
					    (plan_id, user_id, status, price_minor, currency, idempotency_key)
					VALUES ($1,$2,'attended',$3,'INR',$4)
					RETURNING id::text`,
					planID, uid, t.priceINR*100, "seed-past-"+planID+"-"+uid)
				if err != nil {
					return err
				}
				// reviews: booking_id added in migration 0048 (reviews_plan_idx).
				if err := s.exec(`
					INSERT INTO reviews (plan_id, user_id, booking_id, rating, comment)
					VALUES ($1,$2,$3,$4,$5)`,
					planID, uid, bID,
					ratings[s.rng.Intn(len(ratings))],
					reviewComments[s.rng.Intn(len(reviewComments))]); err != nil {
					return err
				}
				n++
			}
			if err := s.exec(`UPDATE plans SET confirmed_count=$2 WHERE id=$1`, planID, n); err != nil {
				return err
			}
		}
	}
	return nil
}

// ─── seedGraph ────────────────────────────────────────────────────────────────

func (s *seeder) seedGraph() error {
	u := s.userIDs
	// Keeper gets 5 accepted connections, 3 pending requests, and 3 incoming waves.
	keeperCity := s.usersInCity(s.keeperCityIdx)

	// 5 friends (accepted connections).
	friendCount := 0
	for _, i := range keeperCity {
		if friendCount >= 5 || i >= len(u) {
			break
		}
		a, b := s.keeper, u[i]
		if friendCount%2 == 1 {
			a, b = b, a
		}
		if err := s.exec(`
			INSERT INTO connections (requester_id, recipient_id, status)
			VALUES ($1,$2,'accepted'::connection_status)`, a, b); err != nil {
			return err
		}
		friendCount++
	}

	// 3 pending requests to the keeper (from outside keeper's friend list).
	reqCount := 0
	for _, i := range s.allIdxs() {
		if reqCount >= 3 || i >= friendCount || i >= len(u) {
			continue
		}
		if err := s.exec(`
			INSERT INTO connections (requester_id, recipient_id, status)
			VALUES ($1,$2,'pending'::connection_status)`, u[i], s.keeper); err != nil {
			return err
		}
		reqCount++
		if reqCount >= 3 {
			break
		}
	}

	// 3 incoming waves (first one is a super wave).
	waveUsers := keeperCity
	if len(waveUsers) < 3 {
		waveUsers = s.allIdxs()
	}
	for k := 0; k < 3 && k < len(waveUsers); k++ {
		action := "wave"
		if k == 0 {
			action = "super"
		}
		targetIdx := waveUsers[(k+friendCount)%len(waveUsers)]
		if targetIdx >= len(u) {
			continue
		}
		if err := s.exec(`
			INSERT INTO swipes (actor_id, target_id, action)
			VALUES ($1,$2,$3)`, u[targetIdx], s.keeper, action); err != nil {
			return err
		}
	}

	// Random same-city connections among seed users.
	seen := map[[2]int]bool{}
	for n := 0; n < 30; n++ {
		a, b := s.rng.Intn(len(u)), s.rng.Intn(len(u))
		if a == b || seen[[2]int{a, b}] || seen[[2]int{b, a}] {
			continue
		}
		if people[a].cityIdx != people[b].cityIdx {
			continue
		}
		seen[[2]int{a, b}] = true
		if err := s.exec(`
			INSERT INTO connections (requester_id, recipient_id, status)
			VALUES ($1,$2,'accepted'::connection_status)`, u[a], u[b]); err != nil {
			return err
		}
	}
	return nil
}

// ─── seedFeed ─────────────────────────────────────────────────────────────────

func (s *seeder) seedFeed() error {
	for i, pt := range postTexts {
		author := s.userIDs[(i*3+1)%len(s.userIDs)]
		created := s.now.Add(-time.Duration(1+i*7+s.rng.Intn(5)) * time.Hour)

		postID, err := s.one(`
			INSERT INTO posts (author_id, body, visibility, created_at, updated_at)
			VALUES ($1,$2,$3,$4,$4) RETURNING id::text`,
			author, pt.body, pt.vis, created)
		if err != nil {
			return err
		}
		s.postCount++

		// post_media — media_type column added migration 0041; thumb_url in 0046.
		if i%4 != 3 {
			seed := fmt.Sprintf("post%d", i)
			if err := s.exec(`
				INSERT INTO post_media (post_id, media_url, thumb_url, media_type, position, width, height)
				VALUES ($1,$2,$3,'image',0,800,1000)`,
				postID,
				"https://picsum.photos/seed/"+seed+"/800/1000",
				"https://picsum.photos/seed/"+seed+"/300/375"); err != nil {
				return err
			}
		}

		// Likes and comments.
		for _, j := range s.rng.Perm(len(s.userIDs))[:2+s.rng.Intn(8)] {
			if err := s.exec(`INSERT INTO likes (post_id, user_id) VALUES ($1,$2) ON CONFLICT DO NOTHING`,
				postID, s.userIDs[j]); err != nil {
				return err
			}
		}
		for c := 0; c < s.rng.Intn(3); c++ {
			if err := s.exec(`INSERT INTO comments (post_id, author_id, body) VALUES ($1,$2,$3)`,
				postID, s.userIDs[s.rng.Intn(len(s.userIDs))],
				commentTexts[s.rng.Intn(len(commentTexts))]); err != nil {
				return err
			}
		}
	}

	// Stories — audience is a DB ENUM story_audience ('connections'|'community').
	// Only 'connections' is used here (no community_id needed).
	friends := s.usersInCity(s.keeperCityIdx)
	captions := []string{
		"Golden hour ✨", "Sunday reset", "Coffee run",
		"Trail views", "Dinner prep", "Rooftop night", "New find!",
	}
	for k := 0; k < 7 && k < len(friends); k++ {
		created := s.now.Add(-time.Duration(1+k*2) * time.Hour)
		seed := fmt.Sprintf("story%d", k)
		if err := s.exec(`
			INSERT INTO stories
			    (author_id, media_url, thumb_url, media_type, caption,
			     audience, created_at, expires_at, width, height)
			VALUES ($1,$2,$3,'image',$4,'connections',$5,$6,1080,1920)`,
			s.userIDs[friends[k%len(friends)]],
			"https://picsum.photos/seed/"+seed+"/1080/1920",
			"https://picsum.photos/seed/"+seed+"/270/480",
			captions[k%len(captions)],
			created, created.Add(24*time.Hour)); err != nil {
			return err
		}
	}
	return nil
}

// ─── seedChats ────────────────────────────────────────────────────────────────

// seedChats creates DM rooms between the keeper and their first 3 city-friends,
// and plan group chats for every plan the keeper booked.
//
// Schema notes:
//   - chat_rooms.plan_id is nullable (FK, not NOT NULL).
//   - For DM rooms: kind='dm', dm_key='<lower>:<higher>', plan_id=NULL.
//   - For plan rooms: kind='plan', plan_id=<uuid>, dm_key=NULL.
func (s *seeder) seedChats() error {
	friends := s.usersInCity(s.keeperCityIdx)
	convos := [][]string{
		{"Hey! Saw you're going to the plan on Friday 🙌", "Yes! Are you joining?", "Definitely. First round is on me 🍻"},
		{"Loved your post about coffee. Any café recs nearby?", "Blue Tokai first, then Dialogues!", "Perfect, going tomorrow ☕"},
		{"Free for the Sunday meetup?", "Count me in. What time?", "7 AM sharp. Bring water!"},
	}
	for c, msgs := range convos {
		if c >= len(friends) {
			break
		}
		friend := s.userIDs[friends[c]]
		lo, hi := s.keeper, friend
		if lo > hi {
			lo, hi = hi, lo
		}
		// DM room: plan_id is NULL; dm_key identifies the pair uniquely.
		room, err := s.one(`
			INSERT INTO chat_rooms (kind, dm_key)
			VALUES ('dm', $1)
			RETURNING id::text`, lo+":"+hi)
		if err != nil {
			return err
		}
		for _, m := range []string{s.keeper, friend} {
			if err := s.exec(`INSERT INTO chat_members (room_id, user_id) VALUES ($1,$2)`, room, m); err != nil {
				return err
			}
		}
		for k, body := range msgs {
			sender := friend
			if k%2 == 1 {
				sender = s.keeper
			}
			if err := s.exec(`
				INSERT INTO messages (room_id, sender_id, body, sent_at)
				VALUES ($1,$2,$3,$4)`,
				room, sender, body,
				s.now.Add(-time.Duration(120-c*30-k*10)*time.Minute)); err != nil {
				return err
			}
		}
	}

	// Plan group rooms — one per plan the keeper is booked on.
	for _, planID := range s.keeperPlanIDs {
		room, err := s.one(`
			INSERT INTO chat_rooms (plan_id, kind)
			VALUES ($1, 'plan')
			RETURNING id::text`, planID)
		if err != nil {
			return err
		}
		// Add all confirmed bookers + the host.
		if err := s.exec(`
			INSERT INTO chat_members (room_id, user_id)
			SELECT $1, user_id FROM bookings WHERE plan_id=$2 AND status='confirmed'
			ON CONFLICT DO NOTHING`, room, planID); err != nil {
			return err
		}
		if err := s.exec(`
			INSERT INTO chat_members (room_id, user_id)
			SELECT $1, host_id FROM plans WHERE id=$2
			ON CONFLICT DO NOTHING`, room, planID); err != nil {
			return err
		}
		if err := s.exec(`
			INSERT INTO messages (room_id, sender_id, body, sent_at)
			SELECT $1, host_id,
			       'Welcome everyone! Meet at the entrance 10 minutes early — look for the HiveMind sticker 🐝',
			       now() - interval '3 hours'
			FROM plans WHERE id=$2`, room, planID); err != nil {
			return err
		}
	}
	return nil
}

// ─── seedCommunitiesEvents ────────────────────────────────────────────────────

func (s *seeder) seedCommunitiesEvents() error {
	// Communities — membership_type is community_type ENUM ('public','private','approval','paid').
	for cityIdx, cList := range communitiesByCityIdx {
		if cityIdx >= len(s.cityIDs) {
			continue
		}
		cityID := s.cityIDs[cityIdx]
		cityUids := s.usersInCity(cityIdx)
		if len(cityUids) == 0 {
			continue
		}
		for i, c := range cList {
			ownerIdx := cityUids[(i*4+2)%len(cityUids)]
			owner := s.userIDs[ownerIdx]
			commID, err := s.one(`
				INSERT INTO communities
				    (name, description, city_id, owner_id, membership_type)
				VALUES ($1,$2,$3,$4,'public'::community_type)
				RETURNING id::text`,
				c.name, c.desc, cityID, owner)
			if err != nil {
				return fmt.Errorf("community %s: %w", c.name, err)
			}
			// Owner as 'owner' role.
			if err := s.exec(`
				INSERT INTO community_members (community_id, user_id, role)
				VALUES ($1,$2,'owner'::community_role)`, commID, owner); err != nil {
				return err
			}
			// 5–10 members.
			n := min(5+s.rng.Intn(6), len(cityUids))
			for _, j := range s.rng.Perm(len(cityUids))[:n] {
				m := s.userIDs[cityUids[j]]
				if m == owner {
					continue
				}
				if err := s.exec(`
					INSERT INTO community_members (community_id, user_id, role)
					VALUES ($1,$2,'member'::community_role)
					ON CONFLICT DO NOTHING`, commID, m); err != nil {
					return err
				}
			}
		}
	}

	// External events — source_url must match '^https?://' (DB CHECK constraint).
	for cityIdx, eList := range externalEventsByCityIdx {
		if cityIdx >= len(s.cityIDs) {
			continue
		}
		cityID := s.cityIDs[cityIdx]
		for i, e := range eList {
			start := time.Date(s.now.Year(), s.now.Month(), s.now.Day(),
				18, 0, 0, 0, time.Local).AddDate(0, 0, 3+i*4)
			if err := s.exec(`
				INSERT INTO external_events
				    (city_id, category_id, title, description, source, source_url,
				     venue_name, image_url, starts_at, ends_at, active)
				VALUES ($1,$2,$3,$4,'seed',$5,$6,$7,$8,$9,true)`,
				cityID, nullableStr(s.cats[e.cat]),
				e.title, e.desc, e.url, e.venueName,
				fmt.Sprintf("https://picsum.photos/seed/event%d_%d/800/450", cityIdx, i),
				start, start.Add(4*time.Hour)); err != nil {
				return fmt.Errorf("external event %s: %w", e.title, err)
			}
		}
	}
	return nil
}

// ─── helpers ──────────────────────────────────────────────────────────────────

// usersInCity returns people[] indices whose cityIdx matches.
func (s *seeder) usersInCity(cityIdx int) []int {
	var out []int
	for i, p := range people {
		if i < len(s.userIDs) && p.cityIdx == cityIdx {
			out = append(out, i)
		}
	}
	return out
}

func (s *seeder) allIdxs() []int {
	out := make([]int, len(s.userIDs))
	for i := range out {
		out[i] = i
	}
	return out
}

// nullableStr returns nil when s is empty, otherwise s (for nullable UUID params).
func nullableStr(str string) any {
	if str == "" {
		return nil
	}
	return str
}

// pick returns n distinct random items from pool.
func pick(r *rand.Rand, pool []string, n int) []string {
	if n > len(pool) {
		n = len(pool)
	}
	out := make([]string, 0, n)
	for _, i := range r.Perm(len(pool))[:n] {
		out = append(out, pool[i])
	}
	return out
}

func max(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "seed:", err)
	os.Exit(1)
}
