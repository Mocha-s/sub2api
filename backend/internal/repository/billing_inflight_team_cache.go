package repository

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/redis/go-redis/v9"
)

func teamInflightKeys(teamID int64) []string {
	zkey, hkey := billingInflightScopeKeys("team:" + strconv.FormatInt(teamID, 10))
	return []string{zkey, hkey}
}

// Keep one lease per request so activity and all three amounts expire together.
var teamInflightScript = redis.NewScript(`
	if ARGV[3] ~= '' then
		local expired = redis.call('ZRANGEBYSCORE', KEYS[1], '-inf', ARGV[1])
		for _, id in ipairs(expired) do
			redis.call('ZREM', KEYS[1], id)
			redis.call('HDEL', KEYS[2], id)
		end
	end
	local team, member, key = 0, 0, 0
	local active = redis.call('ZRANGEBYSCORE', KEYS[1], '(' .. ARGV[1], '+inf')
	for _, id in ipairs(active) do
		if id ~= ARGV[3] then
			local value = redis.call('HGET', KEYS[2], id)
			if not value then return redis.error_reply('missing team reservation amount') end
			local userID, keyID, amount = string.match(value, '^(%d+):(%d+):(.+)$')
			amount = tonumber(amount)
			if not amount then return redis.error_reply('invalid team reservation amount') end
			team = team + amount
			if userID == ARGV[4] then member = member + amount end
			if keyID == ARGV[5] then key = key + amount end
		end
	end
	if ARGV[3] ~= '' then
		redis.call('ZADD', KEYS[1], ARGV[2], ARGV[3])
		redis.call('HSET', KEYS[2], ARGV[3], ARGV[4] .. ':' .. ARGV[5] .. ':' .. ARGV[6])
		if redis.call('PTTL', KEYS[1]) < tonumber(ARGV[7]) then
			redis.call('PEXPIRE', KEYS[1], ARGV[7])
		end
		if redis.call('PTTL', KEYS[2]) < tonumber(ARGV[7]) then
			redis.call('PEXPIRE', KEYS[2], ARGV[7])
		end
	end
	return {string.format('%.8f', team), string.format('%.8f', member), string.format('%.8f', key)}
`)

func (c *billingCache) ReserveTeamInflight(ctx context.Context, teamID, userID, keyID int64, requestID string, amount float64, ttl time.Duration) (service.TeamInflightAmounts, error) {
	if requestID == "" {
		return service.TeamInflightAmounts{}, service.ErrUsageBillingRequestIDRequired
	}
	return c.teamInflightAmounts(ctx, teamID, userID, keyID, requestID, amount, ttl)
}

func (c *billingCache) GetTeamInflightAmounts(ctx context.Context, teamID, userID, keyID int64) (service.TeamInflightAmounts, error) {
	return c.teamInflightAmounts(ctx, teamID, userID, keyID, "", 0, 0)
}

func (c *billingCache) teamInflightAmounts(ctx context.Context, teamID, userID, keyID int64, requestID string, amount float64, ttl time.Duration) (service.TeamInflightAmounts, error) {
	now, ttlMs := time.Now().UnixMilli(), max(ttl.Milliseconds(), 1)
	values, err := teamInflightScript.Run(ctx, c.rdb, teamInflightKeys(teamID), now, now+ttlMs, requestID, userID, keyID, strconv.FormatFloat(amount, 'f', 8, 64), ttlMs).StringSlice()
	var result service.TeamInflightAmounts
	if err != nil {
		return result, err
	}
	if len(values) != 3 {
		return result, fmt.Errorf("unexpected team inflight reservation reply: %v", values)
	}
	for i, out := range []*float64{&result.Team, &result.Member, &result.Key} {
		*out, err = strconv.ParseFloat(values[i], 64)
		if err != nil {
			return service.TeamInflightAmounts{}, err
		}
	}
	return result, nil
}

func (c *billingCache) ReleaseTeamInflight(ctx context.Context, teamID int64, requestID string) error {
	return releaseInflightBalanceScript.Run(ctx, c.rdb, teamInflightKeys(teamID), requestID).Err()
}

func (c *billingCache) RenewTeamInflight(ctx context.Context, teamID int64, requestID string, ttl time.Duration) (bool, error) {
	now, ttlMs := time.Now().UnixMilli(), max(ttl.Milliseconds(), 1)
	n, err := renewInflightBalanceScript.Run(ctx, c.rdb, teamInflightKeys(teamID), requestID, now+ttlMs, ttlMs, now).Int64()
	return n == 1, err
}

func (c *billingCache) HasActiveTeamInflightBalance(ctx context.Context, teamID int64) (bool, error) {
	n, err := c.rdb.ZCount(ctx, teamInflightKeys(teamID)[0], "("+strconv.FormatInt(time.Now().UnixMilli(), 10), "+inf").Result()
	return n > 0, err
}

var _ service.TeamInflightCache = (*billingCache)(nil)
