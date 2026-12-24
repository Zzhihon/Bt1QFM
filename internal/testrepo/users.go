package testrepo

import (
	"sync"

	"Bt1QFM/model"
	"Bt1QFM/repository"
)

// Users 是 repository.UserRepository 的内存替身，只实现按 ID 读用户。
// 其余方法没有实现：被调用即 panic，说明被测代码走到了测试预期之外的路径。
type Users struct {
	repository.UserRepository

	mu    sync.Mutex
	users map[int64]model.User
}

func NewUsers() *Users {
	return &Users{users: map[int64]model.User{}}
}

// Put 放入或改写一个用户（改名即再 Put 一次）
func (u *Users) Put(user model.User) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.users[user.ID] = user
}

// GetUserByID 与 MySQL 实现一样：查不到时返回 nil, nil
func (u *Users) GetUserByID(id int64) (*model.User, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	user, ok := u.users[id]
	if !ok {
		return nil, nil
	}
	return &user, nil
}
