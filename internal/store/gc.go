package store

import json "github.com/bytedance/sonic"

type Expired struct{ Kind, ID, Tree string }

func (s *Store) Expired(days int) ([]Expired, error) {
	rows, err := s.db.Query(`SELECT kind,id,data FROM cache
		WHERE kind!='trust' AND created<unixepoch()-?1*86400 ORDER BY kind,id`, days)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []Expired
	for rows.Next() {
		var item Expired
		var data []byte
		if err := rows.Scan(&item.Kind, &item.ID, &data); err != nil {
			return nil, err
		}
		if item.Kind == "snap" || item.Kind == "recovery" {
			if err := json.Unmarshal(data, &item.Tree); err != nil {
				return nil, err
			}
		}
		list = append(list, item)
	}
	return list, rows.Err()
}
func (s *Store) Forget(item Expired) error {
	_, err := s.db.Exec("DELETE FROM cache WHERE kind=? AND id=?", item.Kind, item.ID)
	return err
}
