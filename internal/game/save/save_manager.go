// Package save セーブファイル管理システム
// JSON形式でのセーブデータ永続化、バージョン管理、整合性チェック機能を提供
package save

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/yuru-sha/gorogue/internal/game/dungeon"
	"github.com/yuru-sha/gorogue/internal/utils/logger"
)

const (
	// SaveDirectory is the directory where save files are stored
	SaveDirectory = "saves"

	// SaveFileName is the name of the save file (PyRogue style)
	SaveFileName = "rogue.sav"

	// BackupExtension is the file extension for backup files
	BackupExtension = ".bak"

	noSaveFileMessage = "No save file"
)

// SaveManager manages save file operations
type SaveManager struct {
	saveDir            string
	defaultSaveDir     string
	saveFilePath       string
	compressionEnabled bool
	backupEnabled      bool
	maxBackups         int
}

// NewSaveManager creates a new save manager
func NewSaveManager() *SaveManager {
	homeDir, err := os.UserHomeDir()
	if err != nil {
		homeDir = "."
	}

	saveDir := filepath.Join(homeDir, ".gorogue", SaveDirectory)

	return &SaveManager{
		saveDir:            saveDir,
		defaultSaveDir:     saveDir,
		compressionEnabled: false,
		backupEnabled:      true,
		maxBackups:         3,
	}
}

// Initialize initializes the save manager
func (sm *SaveManager) Initialize() error {
	// Create save directory if it doesn't exist
	if err := os.MkdirAll(sm.saveDir, 0o755); err != nil {
		logger.Error("Failed to create save directory",
			"path", sm.saveDir,
			"error", err,
		)
		return fmt.Errorf("failed to create save directory: %w", err)
	}

	logger.Info("Save manager initialized",
		"save_dir", sm.saveDir,
		"compression", sm.compressionEnabled,
		"backup", sm.backupEnabled,
	)

	return nil
}

// SaveGame saves the game state (PyRogue style - single save file)
func (sm *SaveManager) SaveGame(saveData *SaveData) error {
	unlock, err := sm.lockSaveFile()
	if err != nil {
		return err
	}
	defer unlock()
	// Update save data
	saveData.SavedAt = time.Now()

	saveFile := sm.getSaveFilePath()

	// Create backup if enabled and file exists
	if sm.backupEnabled && sm.FileExists() {
		if err := sm.createBackup(saveFile); err != nil {
			logger.Warn("Failed to create backup",
				"error", err,
			)
		}
	}

	// Write save data
	if err := sm.writeSaveData(saveData, saveFile); err != nil {
		return fmt.Errorf("failed to write save data: %w", err)
	}

	// Clean up old backups
	if sm.backupEnabled {
		sm.cleanupBackups()
	}

	logger.Info("Game saved successfully",
		"file", saveFile,
		"char_name", saveData.GameInfo.CharName,
		"level", saveData.PlayerData.Level,
		"floor", saveData.DungeonData.CurrentFloor,
	)

	return nil
}

// LoadGame loads the game state (PyRogue style - single save file)
func (sm *SaveManager) LoadGame() (*SaveData, error) {
	unlock, err := sm.lockSaveFile()
	if err != nil {
		return nil, err
	}
	defer unlock()
	return sm.loadGameUnlocked()
}

func (sm *SaveManager) loadGameUnlocked() (*SaveData, error) {
	if !sm.FileExists() {
		return nil, fmt.Errorf("save file does not exist")
	}

	saveFile := sm.getSaveFilePath()
	saveData, err := sm.readSaveData(saveFile)
	if err != nil {
		return nil, fmt.Errorf("failed to read save data: %w", err)
	}
	if err := sm.validateSaveData(saveData); err != nil {
		return nil, err
	}
	logger.Info("Game loaded successfully",
		"file", saveFile,
		"char_name", saveData.GameInfo.CharName,
		"level", saveData.PlayerData.Level,
		"floor", saveData.DungeonData.CurrentFloor,
		"version", saveData.Version,
	)
	return saveData, nil
}

func (sm *SaveManager) consumeSave(prepare func(*SaveData) error) error {
	unlock, err := sm.lockSaveFile()
	if err != nil {
		return fmt.Errorf("failed to load game: %w", err)
	}
	defer unlock()
	saveData, err := sm.loadGameUnlocked()
	if err != nil {
		return fmt.Errorf("failed to load game: %w", err)
	}
	if err := prepare(saveData); err != nil {
		return fmt.Errorf("failed to convert save data: %w", err)
	}
	if err := sm.deleteSaveUnlocked(); err != nil {
		return fmt.Errorf("failed to consume save: %w", err)
	}
	return nil
}

// DeleteSave deletes the save file (PyRogue style - single save file)
func (sm *SaveManager) DeleteSave() error {
	unlock, err := sm.lockSaveFile()
	if err != nil {
		return err
	}
	defer unlock()
	return sm.deleteSaveUnlocked()
}

func (sm *SaveManager) deleteSaveUnlocked() error {
	if !sm.FileExists() {
		return fmt.Errorf("save file does not exist")
	}
	saveFile := sm.getSaveFilePath()
	if err := os.Remove(saveFile); err != nil {
		return fmt.Errorf("failed to delete save file: %w", err)
	}
	sm.cleanupAllBackups()
	logger.Info("Save deleted successfully", "file", saveFile)
	return nil
}

// FileExists checks if a save file exists (PyRogue style - single save file)
func (sm *SaveManager) FileExists() bool {
	saveFile := sm.getSaveFilePath()
	_, err := os.Stat(saveFile)
	return err == nil
}

// GetSaveMetadata returns metadata for the save file
func (sm *SaveManager) GetSaveMetadata() (*SaveMetadata, error) {
	if !sm.FileExists() {
		return nil, fmt.Errorf("save file does not exist")
	}

	// Read from save file
	saveFile := sm.getSaveFilePath()
	saveData, err := sm.readSaveData(saveFile)
	if err != nil {
		return nil, fmt.Errorf("failed to read save data: %w", err)
	}

	return sm.createMetadata(saveData), nil
}

// AutoSave performs an automatic save (PyRogue style)
func (sm *SaveManager) AutoSave(saveData *SaveData) error {
	// In PyRogue, auto-save overwrites the main save file
	logger.Debug("Performing auto-save")
	return sm.SaveGame(saveData)
}

// GetSaveInfo returns formatted information about the save file
func (sm *SaveManager) GetSaveInfo() (string, error) {
	if !sm.FileExists() {
		return noSaveFileMessage, nil
	}

	metadata, err := sm.GetSaveMetadata()
	if err != nil {
		return "", err
	}

	// Format saved time
	savedTime := metadata.SavedAt.Format("2006-01-02 15:04")

	// Create status string
	status := "Active"
	if metadata.IsCompleted {
		if metadata.IsVictory {
			status = "Victory"
		} else {
			status = "Defeated"
		}
	}

	return fmt.Sprintf("%s - Level %d, Floor %d - %s - %s",
		metadata.CharName,
		metadata.Level,
		metadata.Floor,
		status,
		savedTime,
	), nil
}

// GetSaveFileSize returns the size of the save file in bytes
func (sm *SaveManager) GetSaveFileSize() (int64, error) {
	if !sm.FileExists() {
		return 0, fmt.Errorf("save file does not exist")
	}

	saveFile := sm.getSaveFilePath()
	info, err := os.Stat(saveFile)
	if err != nil {
		return 0, err
	}

	return info.Size(), nil
}

// ExportSave exports a save file to the specified path
func (sm *SaveManager) ExportSave(exportPath string) error {
	if !sm.FileExists() {
		return fmt.Errorf("save file does not exist")
	}

	saveFile := sm.getSaveFilePath()

	// Copy file
	if err := sm.copyFile(saveFile, exportPath); err != nil {
		return fmt.Errorf("failed to export save file: %w", err)
	}

	logger.Info("Save exported successfully",
		"export_path", exportPath,
	)

	return nil
}

// ImportSave imports a save file from the specified path
func (sm *SaveManager) ImportSave(importPath string) error {
	// Verify import file exists
	if _, err := os.Stat(importPath); err != nil {
		return fmt.Errorf("import file does not exist: %s", importPath)
	}

	// Read and verify save data
	saveData, err := sm.readSaveData(importPath)
	if err != nil {
		return fmt.Errorf("failed to read import file: %w", err)
	}

	if err := sm.validateSaveData(saveData); err != nil {
		return fmt.Errorf("import file validation failed: %w", err)
	}
	if _, _, err := NewSaveConverter().FromSaveData(saveData); err != nil {
		return fmt.Errorf("import file is not loadable: %w", err)
	}

	// Save to main save file
	if err := sm.SaveGame(saveData); err != nil {
		return fmt.Errorf("failed to save imported data: %w", err)
	}

	logger.Info("Save imported successfully",
		"import_path", importPath,
	)

	return nil
}

// Private methods

func (sm *SaveManager) lockSaveFile() (func(), error) {
	if err := os.MkdirAll(sm.saveDir, 0o755); err != nil {
		return nil, fmt.Errorf("failed to create save directory: %w", err)
	}
	lockFile, err := os.OpenFile(sm.getSaveFilePath()+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("failed to open save lock: %w", err)
	}
	if err := syscall.Flock(int(lockFile.Fd()), syscall.LOCK_EX); err != nil {
		_ = lockFile.Close()
		return nil, fmt.Errorf("failed to acquire save lock: %w", err)
	}
	return func() {
		_ = syscall.Flock(int(lockFile.Fd()), syscall.LOCK_UN)
		_ = lockFile.Close()
	}, nil
}

func (sm *SaveManager) getSaveFilePath() string {
	if sm.saveFilePath != "" {
		return sm.saveFilePath
	}
	return filepath.Join(sm.saveDir, SaveFileName)
}

// SetSaveFilePath selects the save file used for saves, loads, locks, and backups.
func (sm *SaveManager) SetSaveFilePath(path string) {
	if path == "" {
		sm.saveDir = sm.defaultSaveDir
		sm.saveFilePath = ""
		return
	}
	if path == "~" || strings.HasPrefix(path, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			home = "."
		}
		path = filepath.Join(home, strings.TrimLeft(strings.TrimPrefix(path, "~"), "/"))
	}
	sm.saveFilePath = filepath.Clean(path)
	sm.saveDir = filepath.Dir(sm.saveFilePath)
}

func (sm *SaveManager) nextBackupPath() (string, error) {
	entries, err := os.ReadDir(sm.saveDir)
	if err != nil {
		return "", err
	}
	prefix := sm.backupPrefix() + time.Now().Format("20060102_150405") + "_"
	// Retention can remove lower numbers while saves are still arriving in the same second.
	var next uint64
	for _, entry := range entries {
		suffix, ok := strings.CutPrefix(entry.Name(), prefix)
		if !ok || entry.IsDir() || !strings.HasSuffix(suffix, BackupExtension) {
			continue
		}
		if n, err := strconv.ParseUint(strings.TrimSuffix(suffix, BackupExtension), 10, 32); err == nil {
			next = max(next, n+1)
		}
	}
	name := fmt.Sprintf("%s%010d%s", prefix, next, BackupExtension)
	return filepath.Join(sm.saveDir, name), nil
}

func (sm *SaveManager) backupPrefix() string {
	path := sm.getSaveFilePath()
	if absolute, err := filepath.Abs(path); err == nil {
		path = absolute
	}
	defaultPath := filepath.Join(sm.defaultSaveDir, SaveFileName)
	if absolute, err := filepath.Abs(defaultPath); err == nil {
		defaultPath = absolute
	}
	if path == defaultPath {
		return "rogue_"
	}
	digest := sha256.Sum256([]byte(path))
	return fmt.Sprintf("gorogue_%x_", digest[:])
}

func (sm *SaveManager) listBackupFiles() ([]string, error) {
	entries, err := os.ReadDir(sm.saveDir)
	if err != nil {
		return nil, err
	}
	prefix := sm.backupPrefix()
	matches := make([]string, 0)
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if strings.HasPrefix(name, prefix) && strings.HasSuffix(name, BackupExtension) {
			matches = append(matches, filepath.Join(sm.saveDir, name))
		}
	}

	// A filesystem can give successive backups the same modification time.
	sort.Slice(matches, func(i, j int) bool {
		info1, err1 := os.Stat(matches[i])
		info2, err2 := os.Stat(matches[j])
		if err1 != nil || err2 != nil {
			return false
		}
		if info1.ModTime().Equal(info2.ModTime()) {
			return matches[i] > matches[j]
		}
		return info1.ModTime().After(info2.ModTime())
	})

	return matches, nil
}

// writeSaveData writes save data to file
func (sm *SaveManager) writeSaveData(saveData *SaveData, filename string) error {
	// Create directory if it doesn't exist
	if err := os.MkdirAll(filepath.Dir(filename), 0o755); err != nil {
		return err
	}

	// Create temporary file
	tempFile := filename + ".tmp"

	file, err := os.Create(tempFile)
	if err != nil {
		return err
	}
	defer file.Close()

	// Write JSON data
	encoder := json.NewEncoder(file)
	encoder.SetIndent("", "  ") // Pretty print JSON
	if err := encoder.Encode(saveData); err != nil {
		os.Remove(tempFile)
		return err
	}

	// Atomic rename
	if err := os.Rename(tempFile, filename); err != nil {
		os.Remove(tempFile)
		return err
	}

	return nil
}

// readSaveData reads save data from file
func (sm *SaveManager) readSaveData(filename string) (*SaveData, error) {
	file, err := os.Open(filename)
	if err != nil {
		return nil, err
	}
	defer file.Close()

	var saveData SaveData
	decoder := json.NewDecoder(file)
	if err := decoder.Decode(&saveData); err != nil {
		return nil, err
	}

	return &saveData, nil
}

// createMetadata creates metadata from save data
func (sm *SaveManager) createMetadata(saveData *SaveData) *SaveMetadata {
	return &SaveMetadata{
		Version:     saveData.Version,
		SavedAt:     saveData.SavedAt,
		CharName:    saveData.GameInfo.CharName,
		Level:       saveData.PlayerData.Level,
		Floor:       saveData.DungeonData.CurrentFloor,
		PlayTime:    saveData.GameInfo.PlayTime,
		TurnCount:   saveData.GameInfo.TurnCount,
		IsCompleted: saveData.GameInfo.IsCompleted,
		IsVictory:   saveData.GameInfo.IsVictory,
		Seed:        saveData.GameInfo.Seed,
		SlotNumber:  0, // Always 0 for single save file
	}
}

// verifySaveData verifies the integrity of save data
//
//nolint:gocyclo // Save validation intentionally checks every persisted section together.
func (sm *SaveManager) verifySaveData(saveData *SaveData) error {
	// Check version
	if saveData.Version == "" {
		return fmt.Errorf("save data version is empty")
	}

	// Check basic player data
	if saveData.PlayerData.Level < 1 || saveData.PlayerData.Level > 50 {
		return fmt.Errorf("invalid player level: %d", saveData.PlayerData.Level)
	}

	if saveData.PlayerData.HP < 0 || saveData.PlayerData.MaxHP < 1 {
		return fmt.Errorf("invalid player HP: %d/%d", saveData.PlayerData.HP, saveData.PlayerData.MaxHP)
	}

	if saveData.PlayerData.Gold < 0 {
		return fmt.Errorf("invalid player gold: %d", saveData.PlayerData.Gold)
	}

	// Check dungeon data
	if saveData.DungeonData.CurrentFloor < 1 || saveData.DungeonData.CurrentFloor > 26 {
		return fmt.Errorf("invalid current floor: %d", saveData.DungeonData.CurrentFloor)
	}

	// Check inventory consistency
	if len(saveData.PlayerData.Inventory) > 26 {
		return fmt.Errorf("inventory size exceeds maximum: %d", len(saveData.PlayerData.Inventory))
	}

	// Check for duplicate inventory slots
	usedSlots := make(map[int]bool)
	for i := range saveData.PlayerData.Inventory {
		item := saveData.PlayerData.Inventory[i]
		if item.Slot < 0 || item.Slot >= 26 {
			return fmt.Errorf("invalid inventory slot: %d", item.Slot)
		}
		if usedSlots[item.Slot] {
			return fmt.Errorf("duplicate inventory slot: %d", item.Slot)
		}
		usedSlots[item.Slot] = true
	}

	if saveData.DungeonData.RandomState.Draws > dungeon.MaxRandomDraws {
		return fmt.Errorf("dungeon random draw cursor exceeds maximum: %d", saveData.DungeonData.RandomState.Draws)
	}
	for floor, saveFloor := range saveData.DungeonData.Floors {
		if saveFloor == nil {
			return fmt.Errorf("floor %d is missing", floor)
		}
		if err := validateSaveFloorDimensions(saveFloor.Width, saveFloor.Height); err != nil {
			return fmt.Errorf("floor %d: %w", floor, err)
		}
		for monsterIndex := range saveFloor.Monsters {
			if _, err := saveMonsterType(saveFloor.Monsters[monsterIndex].Type); err != nil {
				return fmt.Errorf("floor %d monster %d: %w", floor, monsterIndex, err)
			}
		}
		if saveFloor.RandomState.Draws > dungeon.MaxRandomDraws {
			return fmt.Errorf("floor %d random draw cursor exceeds maximum: %d", floor, saveFloor.RandomState.Draws)
		}
	}

	return nil
}

func (sm *SaveManager) validateSaveData(saveData *SaveData) error {
	if err := sm.verifySaveData(saveData); err != nil {
		return fmt.Errorf("save data integrity check failed: %w", err)
	}
	if err := sm.checkVersionCompatibility(saveData); err != nil {
		return fmt.Errorf("version compatibility check failed: %w", err)
	}
	return nil
}

// checkVersionCompatibility checks if the save file version is compatible
func (sm *SaveManager) checkVersionCompatibility(saveData *SaveData) error {
	if saveData.Version != SaveVersion {
		logger.Warn("Save file version mismatch",
			"save_version", saveData.Version,
			"current_version", SaveVersion,
		)
		return fmt.Errorf("unsupported save file version %q (expected %q)", saveData.Version, SaveVersion)
	}

	return nil
}

func (sm *SaveManager) createBackup(source string) error {
	file, err := os.Open(source)
	if err != nil {
		return err
	}
	defer file.Close()

	path, err := sm.nextBackupPath()
	if err != nil {
		return err
	}
	backup, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(backup, file)
	if err := errors.Join(copyErr, backup.Close()); err != nil {
		_ = os.Remove(backup.Name())
		return err
	}
	return nil
}

// copyFile copies a file from source to destination
func (sm *SaveManager) copyFile(source, destination string) error {
	sourceFile, err := os.Open(source)
	if err != nil {
		return err
	}
	defer sourceFile.Close()

	destFile, err := os.Create(destination)
	if err != nil {
		return err
	}
	defer destFile.Close()

	_, err = io.Copy(destFile, sourceFile)
	return err
}

// cleanupBackups removes old backup files
func (sm *SaveManager) cleanupBackups() {
	matches, err := sm.listBackupFiles()
	if err != nil {
		return
	}

	// Remove old backups
	for i := sm.maxBackups; i < len(matches); i++ {
		if err := os.Remove(matches[i]); err != nil {
			logger.Warn("Failed to remove old backup",
				"file", matches[i],
				"error", err,
			)
		}
	}
}

// cleanupAllBackups removes all backup files
func (sm *SaveManager) cleanupAllBackups() {
	matches, err := sm.listBackupFiles()
	if err != nil {
		return
	}

	for _, match := range matches {
		if err := os.Remove(match); err != nil {
			logger.Warn("Failed to remove backup",
				"file", match,
				"error", err,
			)
		}
	}
}

// calculateChecksum calculates SHA256 checksum of a file
func (sm *SaveManager) calculateChecksum(filename string) (string, error) {
	file, err := os.Open(filename)
	if err != nil {
		return "", err
	}
	defer file.Close()

	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", err
	}

	return fmt.Sprintf("%x", hash.Sum(nil)), nil
}

// GetSaveDirectory returns the save directory path
func (sm *SaveManager) GetSaveDirectory() string {
	return sm.saveDir
}

// GetDetailedSaveInfo returns detailed information about the save file
func (sm *SaveManager) GetDetailedSaveInfo() (map[string]any, error) {
	if !sm.FileExists() {
		return nil, fmt.Errorf("save file does not exist")
	}

	metadata, err := sm.GetSaveMetadata()
	if err != nil {
		return nil, err
	}

	saveFile := sm.getSaveFilePath()
	info, err := os.Stat(saveFile)
	if err != nil {
		return nil, err
	}

	checksum, err := sm.calculateChecksum(saveFile)
	if err != nil {
		checksum = "unknown"
	}

	return map[string]any{
		"char_name":    metadata.CharName,
		"level":        metadata.Level,
		saveFloorKey:   metadata.Floor,
		"play_time":    metadata.PlayTime,
		"turn_count":   metadata.TurnCount,
		"is_completed": metadata.IsCompleted,
		"is_victory":   metadata.IsVictory,
		saveVersionKey: metadata.Version,
		"saved_at":     metadata.SavedAt,
		"file_size":    info.Size(),
		"checksum":     checksum,
		"file_path":    saveFile,
	}, nil
}

// RepairSave attempts to repair a corrupted save file using backup
func (sm *SaveManager) RepairSave() error {
	unlock, err := sm.lockSaveFile()
	if err != nil {
		return err
	}
	defer unlock()
	if !sm.backupEnabled {
		return fmt.Errorf("backup is disabled, cannot repair save")
	}

	// Find the most recent backup
	matches, err := sm.listBackupFiles()
	if err != nil || len(matches) == 0 {
		return fmt.Errorf("no backup files found")
	}

	// Validate the backup before replacing the current save.
	mostRecentBackup := matches[0]
	saveFile := sm.getSaveFilePath()
	saveData, err := sm.readSaveData(mostRecentBackup)
	if err != nil {
		return fmt.Errorf("backup save file is corrupted: %w", err)
	}
	if err := sm.validateSaveData(saveData); err != nil {
		return fmt.Errorf("backup save file is invalid: %w", err)
	}

	if err := sm.copyFile(mostRecentBackup, saveFile); err != nil {
		return fmt.Errorf("failed to restore from backup: %w", err)
	}

	logger.Info("Save file repaired successfully",
		"backup_file", mostRecentBackup,
	)

	return nil
}

// GetDiskUsage returns the total disk usage of save files
func (sm *SaveManager) GetDiskUsage() (int64, error) {
	var totalSize int64

	entries, err := os.ReadDir(sm.saveDir)
	if err != nil {
		return 0, err
	}

	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}

		name := entry.Name()
		if name == filepath.Base(sm.getSaveFilePath()) || strings.HasPrefix(name, sm.backupPrefix()) && strings.HasSuffix(name, BackupExtension) {
			info, err := entry.Info()
			if err != nil {
				continue
			}
			totalSize += info.Size()
		}
	}

	return totalSize, nil
}
