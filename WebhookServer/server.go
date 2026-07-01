package main

import (
	"encoding/json"
	"io"
	"log"
	"net/http"
)

type WebookPayload struct {
	Ref string `json:"ref"`
	Before string `json:"before"`
	After string `json:"after"`

	Repository struct {
		Name string `json:"name"`
	} `json:"repository"`
}

func main(){
	
	//setting up http server
	http.HandleFunc("/webhook", webhookHandler);
	log.Fatal(http.ListenAndServe(":8080",nil));

}


//handler
func webhookHandler (writer http.ResponseWriter, request *http.Request){
	//Checking if it's a POST request.
	if request.Method != "POST"{
		writer.WriteHeader(http.StatusMethodNotAllowed);
	}

	body, err := io.ReadAll(request.Body);

	if err != nil{
		writer.WriteHeader(http.StatusInternalServerError)
		return
	}

	var payload WebookPayload
	if err := json.Unmarshal(body, &payload); err != nil{
		w.WriteHeader(http.StatusBadRequest);
		return
	}

}