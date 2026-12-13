package main

import (
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"io"
	"mime"
	"net/http"

	"os"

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

	// "video" should match the HTML form input name
	file, header, err := r.FormFile("video")
	if err != nil {
		respondWithError(w, http.StatusBadRequest, "Unable to parse form file", err)
		return
	}
	defer file.Close()

	// same as 10 * 1024 * 1024 * 1024.
	const maxMemory = 10 << 30
	maxbytesFile := http.MaxBytesReader(w, file, maxMemory)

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

	testyBytes, err := io.Copy(tempFile, maxbytesFile)
	if err != nil {
		respondWithError(w, http.StatusBadRequest, "Unable to create file copy", err)
		return
	}
	fmt.Println(testyBytes)
	_, err = tempFile.Seek(0, io.SeekStart)
	if err != nil {
		respondWithError(w, http.StatusBadRequest, "Unable reset temp file pointer", err)
		return
	}
	fileExt := strings.Split(mediaType, "/")[1]
	randBytes := make([]byte, 32)
	rand.Read(randBytes)
	randString := base64.RawURLEncoding.EncodeToString(randBytes)
	key := randString + "." + fileExt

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
