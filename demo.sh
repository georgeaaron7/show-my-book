#!/bin/bash

set -e

echo "=== BMS Flash-Sale Engine Demo ==="
echo ""

BASE_URL="http://localhost:8080/api/v1"

echo "1. Registering user..."
REGISTER_RESP=$(curl -s -X POST "$BASE_URL/register" \
  -H "Content-Type: application/json" \
  -d '{"email":"demo@example.com","password":"password123"}')
echo "$REGISTER_RESP" | jq .

TOKEN=$(echo "$REGISTER_RESP" | jq -r '.token')
echo "Token: ${TOKEN:0:50}..."
echo ""

echo "2. Creating event..."
EVENT_RESP=$(curl -s -X POST "$BASE_URL/events" \
  -H "Content-Type: application/json" \
  -H "Authorization: Bearer $TOKEN" \
  -d '{"title":"Rock Concert","description":"Live music","venue":"Madison Square Garden"}')
echo "$EVENT_RESP" | jq .
EVENT_ID=$(echo "$EVENT_RESP" | jq -r '.id')
echo ""

echo "3. Creating show..."
SHOW_RESP=$(curl -s -X POST "$BASE_URL/shows" \
  -H "Content-Type: application/json" \
  -H "Authorization: Bearer $TOKEN" \
  -d "{\"event_id\":\"$EVENT_ID\",\"start_time\":\"2026-07-01T19:00:00Z\",\"end_time\":\"2026-07-01T22:00:00Z\"}")
echo "$SHOW_RESP" | jq .
SHOW_ID=$(echo "$SHOW_RESP" | jq -r '.id')
echo ""

echo "4. Generating seats (10 rows x 20 cols = 200 seats)..."
SEATS_RESP=$(curl -s -X POST "$BASE_URL/shows/$SHOW_ID/seats" \
  -H "Content-Type: application/json" \
  -H "Authorization: Bearer $TOKEN" \
  -d '{"rows":10,"cols":20}')
echo "$SEATS_RESP" | jq '{message: .message, total: .total}'
SEAT_ID=$(echo "$SEATS_RESP" | jq -r '.seats[0].id')
echo "First seat ID: $SEAT_ID"
echo ""

echo "5. Locking seat..."
LOCK_RESP=$(curl -s -X POST "$BASE_URL/seats/$SEAT_ID/lock" \
  -H "Authorization: Bearer $TOKEN")
echo "$LOCK_RESP" | jq '{seat_status: .seat.status, expires_at: .expires_at}'
echo ""

echo "6. Confirming booking..."
CONFIRM_RESP=$(curl -s -X POST "$BASE_URL/seats/$SEAT_ID/confirm" \
  -H "Authorization: Bearer $TOKEN")
echo "$CONFIRM_RESP" | jq '{status: .status, confirmed_at: .confirmed_at}'
echo ""

echo "=== Demo Complete ==="
echo ""
echo "Try locking the same seat again (should fail):"
curl -s -X POST "$BASE_URL/seats/$SEAT_ID/lock" \
  -H "Authorization: Bearer $TOKEN" | jq .
