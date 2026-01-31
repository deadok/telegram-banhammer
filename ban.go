package main

import (
	"context"
	"encoding/csv"
	"fmt"
	log "github.com/go-pkgz/lgr"
	"github.com/gotd/td/tg"
	"io"
	"os"
	"strconv"
	"strings"
)

// bans users from given file, cleans up their messages and kicks them afterwards.
// in case of errors during the run, writes unprocessed errors back to the same file.
func banAndKickUsers(ctx context.Context, api *tg.Client, channel *tg.Channel, filePath string, banByUserName bool) {
	var users []*tg.InputPeerUser
	var err error

	if banByUserName {
		users, err = readUserIDsFromUserNamesCSV(ctx, api, filePath)
	} else {
		users, err = readUserIDsFromCSV(filePath)
	}
	if err != nil {
		log.Printf("[ERROR] error reading users from the file %s: %v", filePath, err)
		return
	}

	stoppedIndex := banUserAndClearMessages(ctx, api, channel, users)

	// save unprocessed users to the new file, so that it would be easier to restart the process
	if stoppedIndex == len(users)-1 {
		return
	}
	if stoppedIndex == 0 {
		log.Printf("[INFO] Canceled without processing any entries, restart the same command to ban users")
	}

	usersToBan := make([]banUserInfo, len(users[stoppedIndex:]))
	for i, user := range users[stoppedIndex:] {
		usersToBan[i] = banUserInfo{userID: user.UserID, accessHash: user.AccessHash}
	}

	e := writeUsersToFile(usersToBan, filePath)

	if e != nil {
		log.Printf("[ERROR] Error writing rest of users to ban after context cancel to file: %v", e)
	} else {
		log.Printf("[INFO] Success, rest of users (%d-%d) to ban after context cancel written to the same file %s, restart the same command to ban users",
			stoppedIndex,
			len(users),
			filePath)
	}
}

// banUserAndClearMessages bans users and clears their messages, and returns number of processed users as result
func banUserAndClearMessages(ctx context.Context, api *tg.Client, channel *tg.Channel, users []*tg.InputPeerUser) int {
	for i, user := range users {
		log.Printf("[DEBUG] Banning and kicking user %d forever", user.UserID)
		log.Printf("[DEBUG] Deleting messages by the user %d", user.UserID)
		_, err := api.ChannelsDeleteParticipantHistory(ctx, &tg.ChannelsDeleteParticipantHistoryRequest{
			Channel:     channel.AsInput(),
			Participant: user,
		})
		if err != nil {
			log.Printf("[ERROR] error deleting messages by the user %d: %v", user.UserID, err)
		}
		_, err = api.ChannelsEditBanned(ctx, &tg.ChannelsEditBannedRequest{
			Channel:     channel.AsInput(),
			Participant: user,
			BannedRights: tg.ChatBannedRights{
				ViewMessages: true,
				SendMessages: true,
				SendMedia:    true,
				SendStickers: true,
				SendGifs:     true,
				SendGames:    true,
				SendInline:   true,
				EmbedLinks:   true,
				SendPolls:    true,
				ChangeInfo:   true,
				InviteUsers:  true,
				PinMessages:  true,
				UntilDate:    0, // forever
			},
		})
		if err != nil {
			log.Printf("[ERROR] error banning user %d: %v", user.UserID, err)
		}
		// do not attempt to ban users after the context is canceled
		select {
		case <-ctx.Done():
			return i
		default:
		}
		log.Printf("[INFO] Done processing #%d/%d", i+1, len(users))
	}
	return len(users) - 1
}

// readUserIDsFromCSV reads user IDs from the second column of tab-separated CSV file
func readUserIDsFromCSV(filePath string) ([]*tg.InputPeerUser, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return nil, fmt.Errorf("error opening %s: %w", filePath, err)
	}

	var ids []*tg.InputPeerUser
	var sawFirstRow bool
	r := csv.NewReader(f)
	r.Comma = '\t'
	for {
		record, e := r.Read()

		if e == io.EOF {
			break
		}
		if e != nil {
			return nil, fmt.Errorf("error reading %s: %w", filePath, e)
		}

		if !sawFirstRow {
			sawFirstRow = true
			continue
		}

		// user ID should be second column and accessHash is third
		if len(record) < 3 {
			continue
		}

		id, convErr := strconv.Atoi(record[1])
		if convErr != nil {
			log.Printf("[WARN] error converting %s id to int: %v", record[1], convErr)
			continue
		}
		accessHash, accessConvErr := strconv.Atoi(record[2])
		if convErr != nil {
			log.Printf("[WARN] error converting %s accessHash to int: %v", record[1], accessConvErr)
			continue
		}
		ids = append(ids, &tg.InputPeerUser{
			UserID:     int64(id),
			AccessHash: int64(accessHash),
		})
	}
	return ids, nil
}

// readUserIDsFromUserNamesCSV reads user names from the file and converts them into userids and hashes
func readUserIDsFromUserNamesCSV(ctx context.Context, api *tg.Client, filePath string) ([]*tg.InputPeerUser, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return nil, fmt.Errorf("error opening %s: %w", filePath, err)
	}

	var ids []*tg.InputPeerUser
	var sawFirstRow bool
	r := csv.NewReader(f)
	r.Comma = '\t'
	for {
		record, e := r.Read()

		if e == io.EOF {
			break
		}
		if e != nil {
			return nil, fmt.Errorf("error reading %s: %w", filePath, e)
		}

		if !sawFirstRow {
			sawFirstRow = true
			continue
		}

		// user ID should be second column and accessHash is third
		if len(record) < 1 {
			continue
		}
		inputUser, err := resolveUsernameToInputUser(ctx, api, record[0])
		if err != nil {
			return nil, err
		}
		ids = append(ids, &tg.InputPeerUser{
			UserID:     inputUser.UserID,
			AccessHash: inputUser.AccessHash,
		})
	}
	return ids, nil
}

func resolveUsernameToInputUser(ctx context.Context, api *tg.Client, uname string) (*tg.InputUser, error) {
	u := strings.TrimSpace(uname)
	u = strings.TrimPrefix(u, "@")
	if u == "" {
		return nil, fmt.Errorf("empty username")
	}

	res, err := api.ContactsResolveUsername(ctx, &tg.ContactsResolveUsernameRequest{
		Username: u,
	})
	if err != nil {
		return nil, fmt.Errorf("resolve %q: %w", uname, err)
	}

	// Нам нужен именно пользователь (не канал/группа).
	// В ответе будет peer + users/chats. :contentReference[oaicite:2]{index=2}
	// Упростим: найдём первого *tg.User.
	var user *tg.User
	for _, x := range res.Users {
		if uu, ok := x.(*tg.User); ok {
			user = uu
			break
		}
	}
	if user == nil {
		return nil, fmt.Errorf("resolved %q but no user in response", uname)
	}
	if user.AccessHash == 0 {
		return nil, fmt.Errorf("resolved %q but access_hash missing", uname)
	}

	return &tg.InputUser{
		UserID:     user.ID,
		AccessHash: user.AccessHash,
	}, nil
}
