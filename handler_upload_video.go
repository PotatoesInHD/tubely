package main

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"os/exec"
	"path"
	"strings"

	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/bootdotdev/learn-file-storage-s3-golang-starter/internal/auth"
	"github.com/google/uuid"
)

func (cfg *apiConfig) handlerUploadVideo(w http.ResponseWriter, r *http.Request) {

	videoIDString := r.PathValue("videoID")
	videoID, err := uuid.Parse(videoIDString)
	if err != nil {
		respondWithError(w, http.StatusBadRequest, "Invalid ID", err)
		return
	}
	token, err := auth.GetBearerToken(r.Header)
	if err != nil {
		respondWithError(w, http.StatusUnauthorized, "Couldn't find JWT", err)
		return
	}
	userID, err := auth.ValidateJWT(token, cfg.jwtSecret)
	if err != nil {
		respondWithError(w, http.StatusUnauthorized, "Couldn't validate JWT", err)
		return
	}
	fmt.Println("uploading video", videoID, "by user", userID)

	videoData, err := cfg.db.GetVideo(videoID)
	if videoData.UserID != userID {
		respondWithError(w, http.StatusUnauthorized, "Incorrect User ID", err)
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, 10<<30)
	file, header, err := r.FormFile("video")
	if err != nil {
		var maxErr *http.MaxBytesError
		// max bytes reader error returns err as *http.MaxBytesError
		if errors.As(err, &maxErr) {
			respondWithError(w, http.StatusRequestEntityTooLarge, "file too big", err)
			return
		}
		respondWithError(w, http.StatusBadRequest, "Unable to parse form file", err)
		return
	}
	defer file.Close()

	mediaType, _, err := mime.ParseMediaType(header.Header.Get("Content-Type"))
	if err != nil {
		respondWithError(w, http.StatusBadRequest, "err parsing media type", err)
		return
	}
	if mediaType != "video/mp4" {
		respondWithError(w, http.StatusBadRequest, "invalid media type", err)
		return
	}

	tempFile, err := os.CreateTemp("", "tubely-upload.mp4")
	if err != nil {
		respondWithError(w, http.StatusBadRequest, "error copying temp file", err)
		return
	}
	defer os.Remove(tempFile.Name())
	defer tempFile.Close()

	_, err = io.Copy(tempFile, file)
	if err != nil {
		respondWithError(w, http.StatusBadRequest, "Unable to create file copy", err)
		return
	}
	_, err = tempFile.Seek(0, io.SeekStart)
	if err != nil {
		respondWithError(w, http.StatusBadRequest, "Unable reset temp file pointer", err)
		return
	}

	orientation, err := getVideoAspectRatio(tempFile.Name())
	fileExt := strings.Split(mediaType, "/")[1]
	randBytes := make([]byte, 32)
	rand.Read(randBytes)
	randString := base64.RawURLEncoding.EncodeToString(randBytes)
	// adds slashes to the key.
	key := path.Join(orientation, randString+"."+fileExt)

	s3params := s3.PutObjectInput{
		Bucket:      &cfg.s3Bucket,
		Key:         &key,
		Body:        tempFile,
		ContentType: &mediaType,
	}

	_, err = cfg.s3Client.PutObject(r.Context(), &s3params)
	if err != nil {
		respondWithError(w, http.StatusBadRequest, "error uploading video", err)
		return
	}

	newURL := fmt.Sprintf(
		"https://%s.s3.%s.amazonaws.com/%s",
		cfg.s3Bucket,
		cfg.s3Region,
		key,
	)
	videoData.VideoURL = &newURL

	if err := cfg.db.UpdateVideo(videoData); err != nil {
		respondWithError(w, http.StatusBadRequest, "Unable to update url", err)
		return
	}
	respondWithJSON(w, http.StatusOK, videoData)
}

func getVideoAspectRatio(filePath string) (string, error) {
	execCmd := exec.Command("ffprobe", "-v", "error", "-print_format", "json", "-show_streams", filePath)
	var b bytes.Buffer
	execCmd.Stdout = &b
	err := execCmd.Run()
	if err != nil {
		return "", err
	}

	type Streams struct {
		Width  int `json:"width,omitempty"`
		Height int `json:"height,omitempty"`
	}
	type Root struct {
		Streams []Streams `json:"streams,omitempty"`
	}

	data := Root{}
	if err := json.Unmarshal(b.Bytes(), &data); err != nil {
		return "", err
	}
	var aspectRatio int
	if data.Streams[0].Width != 0 {
		aspectRatio = (data.Streams[0].Width * 16) / data.Streams[0].Height
	}
	fmt.Println(aspectRatio, data.Streams[0].Height, data.Streams[0].Width)
	switch aspectRatio {
	case 28:
		return "landscape", nil
	case 9:
		return "portrait", nil
	default:
		return "other", nil
	}
}
